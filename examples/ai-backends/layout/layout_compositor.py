#!/usr/bin/env python3
"""Compose several LiveForge streams into one multi-source layout with ffmpeg.

The compositor is an external ffmpeg process: it reads every ``--input`` as a
live source, builds a ``-filter_complex`` graph for the selected layout, and
publishes the result to LiveForge over WHIP or RTMP. Supported layouts:

* ``grid``   - square-ish grid (columns = ceil(sqrt(N))), up to 9 inputs
* ``hstack`` - all inputs side by side in one row
* ``vstack`` - all inputs stacked in one column
* ``pip``    - input 1 as a picture-in-picture over input 0
* ``switch`` - input 0 as base, other inputs overlaid during timed windows

Standard library only. See docs/recipes/multicamera-layout.md.
"""

from __future__ import annotations

import argparse
import json
import math
import os
import re
import subprocess
import sys
import tempfile
import urllib.parse
from dataclasses import dataclass
from typing import Dict, List, Optional, Sequence, Tuple

MAX_INPUTS = 9
MIN_SIZE = 128
MAX_SIZE = 7680
MAX_STREAM_KEY_BYTES = 256
MAX_ERROR_BYTES = 512
DEFAULT_SIZE = "1280x720"
DEFAULT_FPS = 30
DEFAULT_VIDEO_BITRATE = "2500k"
DEFAULT_WHIP_AUDIO_BITRATE = "64k"
DEFAULT_RTMP_AUDIO_BITRATE = "128k"
DEFAULT_PIP_WIDTH = 0.25
DEFAULT_PIP_POSITION = "bottom-right"
MIN_PIP_WIDTH = 0.1
MAX_PIP_WIDTH = 0.9
DEFAULT_MARGIN = 16
MIN_PIP_PIXELS = 16

LAYOUT_KINDS = ("grid", "hstack", "vstack", "pip", "switch")
PIP_POSITIONS = ("top-left", "top-right", "bottom-left", "bottom-right")

_SIZE_RE = re.compile(r"^(\d+)[xX](\d+)$")
_SWITCH_RE = re.compile(r"^(\d+):(\d+)-(\d+)$")
_BITRATE_RE = re.compile(r"^\d+[kKmM]?$")


class LayoutError(RuntimeError):
    """Raised for invalid options, layouts, or schedules."""


class ComposeError(RuntimeError):
    """Raised when the ffmpeg process fails."""


@dataclass(frozen=True)
class LayoutSpec:
    kind: str = "grid"
    width: int = 1280
    height: int = 720
    fps: int = 30
    pip_width: float = DEFAULT_PIP_WIDTH
    pip_position: str = DEFAULT_PIP_POSITION
    margin: int = DEFAULT_MARGIN


@dataclass(frozen=True)
class SwitchEntry:
    input_index: int
    start_ms: int
    end_ms: int


@dataclass(frozen=True)
class Config:
    stream_key: str
    inputs: Sequence[str] = ()
    layout: str = "grid"
    protocol: str = "whip"
    rtmp_url: str = ""
    whip_url: str = ""
    token: str = ""
    size: str = DEFAULT_SIZE
    fps: int = DEFAULT_FPS
    video_bitrate: str = DEFAULT_VIDEO_BITRATE
    audio_bitrate: str = ""
    audio_input: int = 0
    pip_width: float = DEFAULT_PIP_WIDTH
    pip_position: str = DEFAULT_PIP_POSITION
    margin: int = DEFAULT_MARGIN
    switches: Sequence[str] = ()
    gop: int = 0
    ffmpeg: str = "ffmpeg"
    dry_run: bool = False

    def layout_spec(self) -> LayoutSpec:
        width, height = parse_size(self.size)
        return LayoutSpec(
            kind=self.layout,
            width=width,
            height=height,
            fps=self.fps,
            pip_width=self.pip_width,
            pip_position=self.pip_position,
            margin=self.margin,
        )


def parse_size(value: str) -> Tuple[int, int]:
    """Parse ``WIDTHxHEIGHT`` and require even dimensions within bounds."""
    match = _SIZE_RE.match(value or "")
    if not match:
        raise LayoutError(f"invalid size {value!r}: expected WIDTHxHEIGHT such as 1280x720")
    width, height = int(match.group(1)), int(match.group(2))
    for name, dim in (("width", width), ("height", height)):
        if dim < MIN_SIZE or dim > MAX_SIZE:
            raise LayoutError(
                f"invalid size {value!r}: {name} must be between {MIN_SIZE} and {MAX_SIZE}"
            )
        if dim % 2:
            raise LayoutError(f"invalid size {value!r}: {name} must be even")
    return width, height


def _even(value: int) -> int:
    return value - (value % 2)


def parse_switches(raw_entries: Sequence[str], inputs_count: int) -> List[SwitchEntry]:
    """Parse ``INDEX:START_MS-END_MS`` entries sorted by start time."""
    if inputs_count < 2:
        raise LayoutError("switch layout needs at least 2 inputs")
    if not raw_entries:
        raise LayoutError("switch layout requires at least one --switch INDEX:START_MS-END_MS entry")
    entries: List[SwitchEntry] = []
    seen = set()
    for raw in raw_entries:
        text = (raw or "").strip() if isinstance(raw, str) else ""
        match = _SWITCH_RE.match(text)
        if not match:
            raise LayoutError(
                f"invalid --switch {raw!r}: expected INDEX:START_MS-END_MS, for example 2:5000-9000"
            )
        index, start_ms, end_ms = (int(part) for part in match.groups())
        if index == 0:
            raise LayoutError(
                f"invalid --switch {raw!r}: input 0 is the base input; use an index in 1..{inputs_count - 1}"
            )
        if index >= inputs_count:
            raise LayoutError(
                f"invalid --switch {raw!r}: input index {index} is out of range 1..{inputs_count - 1}"
            )
        if end_ms <= start_ms:
            raise LayoutError(f"invalid --switch {raw!r}: END_MS must be greater than START_MS")
        if index in seen:
            raise LayoutError(f"invalid --switch {raw!r}: input {index} is already used by another switch")
        seen.add(index)
        entries.append(SwitchEntry(index, start_ms, end_ms))
    return _order_switch_entries(entries)


def _order_switch_entries(entries: Sequence[SwitchEntry]) -> List[SwitchEntry]:
    ordered = sorted(entries, key=lambda entry: (entry.start_ms, entry.end_ms))
    for prev, cur in zip(ordered, ordered[1:]):
        if cur.start_ms < prev.end_ms:
            raise LayoutError(
                f"switch windows overlap: {prev.start_ms}-{prev.end_ms} and {cur.start_ms}-{cur.end_ms}"
            )
    return ordered


def format_seconds(ms: int) -> str:
    """Format milliseconds as seconds without trailing zeros (500 -> 0.5)."""
    whole, frac = divmod(ms, 1000)
    if frac == 0:
        return str(whole)
    return f"{whole}.{frac:03d}".rstrip("0")


def _require_even_size(spec: LayoutSpec) -> Tuple[int, int]:
    width, height = spec.width, spec.height
    if width < MIN_SIZE or width > MAX_SIZE or height < MIN_SIZE or height > MAX_SIZE:
        raise LayoutError(f"invalid size {width}x{height}: dimensions must be between {MIN_SIZE} and {MAX_SIZE}")
    if width % 2 or height % 2:
        raise LayoutError(f"invalid size {width}x{height}: width and height must be even")
    if not isinstance(spec.fps, int) or spec.fps < 1 or spec.fps > 60:
        raise LayoutError(f"invalid fps {spec.fps!r}: must be between 1 and 60")
    return width, height


def _fit_chain(input_index: int, out_w: int, out_h: int, fps: int, label: str) -> str:
    return (
        f"[{input_index}:v]fps={fps},"
        f"scale={out_w}:{out_h}:force_original_aspect_ratio=decrease,"
        f"pad={out_w}:{out_h}:(ow-iw)/2:(oh-ih)/2:color=black,setsar=1[{label}]"
    )


def build_filtergraph(spec: LayoutSpec, inputs_count: int, entries: Sequence[SwitchEntry]) -> str:
    """Build the ``-filter_complex`` graph producing a ``[v]`` output."""
    width, height = _require_even_size(spec)
    if spec.kind not in LAYOUT_KINDS:
        raise LayoutError(f"unknown layout {spec.kind!r}: expected one of {', '.join(LAYOUT_KINDS)}")
    if inputs_count < 2:
        raise LayoutError(f"{spec.kind} layout needs at least 2 inputs, got {inputs_count}")
    if inputs_count > MAX_INPUTS:
        raise LayoutError(f"{spec.kind} layout supports at most {MAX_INPUTS} inputs, got {inputs_count}")
    if spec.kind == "pip":
        return _build_pip_graph(spec, inputs_count, width, height)
    if spec.kind == "switch":
        return _build_switch_graph(spec, inputs_count, entries, width, height)
    return _build_tiled_graph(spec, inputs_count, width, height)


def _build_tiled_graph(spec: LayoutSpec, inputs_count: int, width: int, height: int) -> str:
    if spec.kind == "grid":
        cols = math.ceil(math.sqrt(inputs_count))
        rows = math.ceil(inputs_count / cols)
    elif spec.kind == "hstack":
        cols, rows = inputs_count, 1
    else:
        cols, rows = 1, inputs_count
    cell_w = _even(width // cols)
    cell_h = _even(height // rows)
    if cell_w < 2 or cell_h < 2:
        raise LayoutError(f"{spec.kind} cells would be too small for {inputs_count} inputs at {width}x{height}")
    chains = [_fit_chain(index, cell_w, cell_h, spec.fps, f"s{index}") for index in range(inputs_count)]
    positions = "|".join(
        f"{(index % cols) * cell_w}_{(index // cols) * cell_h}" for index in range(inputs_count)
    )
    inputs = "".join(f"[s{index}]" for index in range(inputs_count))
    chains.append(
        f"{inputs}xstack=inputs={inputs_count}:layout={positions}:fill=black:shortest=1[grid]"
    )
    chains.append(f"[grid]pad={width}:{height}:(ow-iw)/2:(oh-ih)/2:color=black[v]")
    return ";".join(chains)


def _build_pip_graph(spec: LayoutSpec, inputs_count: int, width: int, height: int) -> str:
    if inputs_count != 2:
        raise LayoutError(f"pip layout needs exactly 2 inputs, got {inputs_count}")
    if spec.pip_position not in PIP_POSITIONS:
        raise LayoutError(
            f"invalid --pip-position {spec.pip_position!r}: expected one of {', '.join(PIP_POSITIONS)}"
        )
    if not isinstance(spec.pip_width, (int, float)) or not (
        MIN_PIP_WIDTH <= spec.pip_width <= MAX_PIP_WIDTH
    ):
        raise LayoutError(
            f"invalid --pip-width {spec.pip_width!r}: must be between {MIN_PIP_WIDTH} and {MAX_PIP_WIDTH}"
        )
    if spec.margin < 0:
        raise LayoutError(f"invalid --margin {spec.margin}: must not be negative")
    pip_w = _even(int(width * spec.pip_width))
    pip_h = _even(int(pip_w * height / width))
    if pip_w < MIN_PIP_PIXELS or pip_h < MIN_PIP_PIXELS:
        raise LayoutError(f"pip overlay would be too small ({pip_w}x{pip_h})")
    if pip_w + spec.margin > width or pip_h + spec.margin > height:
        raise LayoutError(
            f"invalid --margin {spec.margin}: pip {pip_w}x{pip_h} does not fit in {width}x{height}"
        )
    x = spec.margin if spec.pip_position.endswith("left") else width - pip_w - spec.margin
    y = spec.margin if spec.pip_position.startswith("top") else height - pip_h - spec.margin
    return ";".join(
        [
            _fit_chain(0, width, height, spec.fps, "base"),
            _fit_chain(1, pip_w, pip_h, spec.fps, "pip"),
            f"[base][pip]overlay={x}:{y}[v]",
        ]
    )


def _build_switch_graph(
    spec: LayoutSpec,
    inputs_count: int,
    entries: Sequence[SwitchEntry],
    width: int,
    height: int,
) -> str:
    if not entries:
        raise LayoutError("switch layout requires at least one --switch entry")
    seen = set()
    for entry in entries:
        if entry.input_index < 1 or entry.input_index >= inputs_count:
            raise LayoutError(f"switch input index {entry.input_index} is out of range 1..{inputs_count - 1}")
        if entry.end_ms <= entry.start_ms:
            raise LayoutError(f"switch window {entry.start_ms}-{entry.end_ms} has no positive duration")
        if entry.input_index in seen:
            raise LayoutError(f"switch input {entry.input_index} is used by more than one window")
        seen.add(entry.input_index)
    ordered = _order_switch_entries(entries)
    chains = [_fit_chain(0, width, height, spec.fps, "base")]
    for entry in ordered:
        chains.append(_fit_chain(entry.input_index, width, height, spec.fps, f"sw{entry.input_index}"))
    previous = "base"
    for position, entry in enumerate(ordered, start=1):
        label = "v" if position == len(ordered) else f"o{position}"
        start, end = format_seconds(entry.start_ms), format_seconds(entry.end_ms)
        chains.append(
            f"[{previous}][sw{entry.input_index}]overlay=0:0:enable='between(t,{start},{end})'[{label}]"
        )
        previous = label
    return ";".join(chains)


def validate_stream_key(stream_key: str) -> str:
    key = (stream_key or "").strip().strip("/")
    if not key:
        raise LayoutError("stream key is required")
    if len(key.encode("utf-8")) > MAX_STREAM_KEY_BYTES:
        raise LayoutError(f"stream key must be at most {MAX_STREAM_KEY_BYTES} bytes")
    if any(ch.isspace() for ch in key) or "?" in key or "#" in key:
        raise LayoutError("stream key must not contain whitespace, '?', or '#'")
    return key


def publish_url(cfg: Config) -> str:
    """Build the WHIP or RTMP publish URL, including ``?token=`` when set."""
    key = validate_stream_key(cfg.stream_key)
    if cfg.protocol == "whip":
        base = cfg.whip_url.strip().rstrip("/")
        if not base:
            raise LayoutError("--whip-url or LIVEFORGE_WHIP_URL is required for the whip protocol")
    elif cfg.protocol == "rtmp":
        base = cfg.rtmp_url.strip().rstrip("/")
        if not base:
            raise LayoutError("--rtmp-url or LIVEFORGE_RTMP_URL is required for the rtmp protocol")
    else:
        raise LayoutError(f"unsupported protocol {cfg.protocol!r}")
    url = base + "/" + urllib.parse.quote(key, safe="/@")
    token = cfg.token.strip()
    if token:
        separator = "&" if "?" in url else "?"
        url += separator + "token=" + urllib.parse.quote(token, safe="")
    return url


def redact_url(url: str) -> str:
    """Mask the value of a ``token`` query parameter for display."""
    head, marker, query = url.partition("?")
    if not marker:
        return url
    parts = []
    for part in query.split("&"):
        name, equals, _ = part.partition("=")
        parts.append(f"{name}=***" if equals and name == "token" else part)
    return head + "?" + "&".join(parts)


def _double_bitrate(value: str) -> str:
    match = re.fullmatch(r"(\d+)([kKmM]?)", value.strip())
    if not match:
        return value
    return f"{int(match.group(1)) * 2}{match.group(2)}"


def build_ffmpeg_command(cfg: Config) -> List[str]:
    """Build the ffmpeg argument list that composites and publishes the layout."""
    inputs_count = len(cfg.inputs)
    if inputs_count < 2:
        raise LayoutError(f"at least 2 --input streams are required, got {inputs_count}")
    if inputs_count > MAX_INPUTS:
        raise LayoutError(f"at most {MAX_INPUTS} --input streams are supported, got {inputs_count}")
    if any(not str(source).strip() for source in cfg.inputs):
        raise LayoutError("--input values must not be empty")
    if cfg.protocol not in ("whip", "rtmp"):
        raise LayoutError(f"unsupported protocol {cfg.protocol!r}")
    if not (0 <= cfg.audio_input < inputs_count):
        raise LayoutError(f"invalid --audio-input {cfg.audio_input}: expected 0..{inputs_count - 1}")
    if cfg.layout == "switch":
        entries = parse_switches(list(cfg.switches), inputs_count)
    else:
        if cfg.switches:
            raise LayoutError("--switch entries are only valid with --layout switch")
        entries = []
    if not _BITRATE_RE.match(cfg.video_bitrate or ""):
        raise LayoutError("--video-bitrate must look like 2500k")
    if cfg.audio_bitrate and not _BITRATE_RE.match(cfg.audio_bitrate):
        raise LayoutError("--audio-bitrate must look like 64k")
    if cfg.gop < 0:
        raise LayoutError("--gop must not be negative")
    spec = cfg.layout_spec()
    graph = build_filtergraph(spec, inputs_count, entries)
    output_url = publish_url(cfg)
    gop = cfg.gop or spec.fps * 2
    if cfg.protocol == "whip":
        audio_codec, default_audio_bitrate = "libopus", DEFAULT_WHIP_AUDIO_BITRATE
    else:
        audio_codec, default_audio_bitrate = "aac", DEFAULT_RTMP_AUDIO_BITRATE
    command: List[str] = [cfg.ffmpeg, "-hide_banner", "-loglevel", "warning", "-nostdin"]
    for source in cfg.inputs:
        command += ["-i", str(source)]
    command += [
        "-filter_complex", graph,
        "-map", "[v]",
        "-map", f"{cfg.audio_input}:a:0?",
        "-c:v", "libx264",
        "-preset", "veryfast",
        "-tune", "zerolatency",
        "-pix_fmt", "yuv420p",
        "-b:v", cfg.video_bitrate,
        "-maxrate", cfg.video_bitrate,
        "-bufsize", _double_bitrate(cfg.video_bitrate),
        "-g", str(gop),
        "-keyint_min", str(gop),
        "-sc_threshold", "0",
        "-c:a", audio_codec,
        "-b:a", cfg.audio_bitrate or default_audio_bitrate,
        "-ar", "48000",
        "-ac", "2",
        "-f", "whip" if cfg.protocol == "whip" else "flv",
        output_url,
    ]
    return command


def dry_run_plan(cfg: Config, command: Sequence[str]) -> Dict[str, object]:
    url = publish_url(cfg)
    return {
        "dry_run": True,
        "stream_key": validate_stream_key(cfg.stream_key),
        "layout": cfg.layout,
        "protocol": cfg.protocol,
        "inputs": len(cfg.inputs),
        "output_url": redact_url(url),
        "command": [redact_url(arg) for arg in command],
    }


def run_stats(cfg: Config, output_url: str) -> Dict[str, object]:
    return {
        "stream_key": validate_stream_key(cfg.stream_key),
        "layout": cfg.layout,
        "protocol": cfg.protocol,
        "inputs": len(cfg.inputs),
        "output_url": redact_url(output_url),
    }


def run_ffmpeg(command: Sequence[str]) -> None:
    with tempfile.TemporaryFile() as stderr_file:
        try:
            proc = subprocess.Popen(
                list(command),
                stdin=subprocess.DEVNULL,
                stdout=subprocess.DEVNULL,
                stderr=stderr_file,
            )
        except OSError as exc:
            raise ComposeError(f"failed to start ffmpeg: {exc}") from exc
        try:
            code = proc.wait()
        except KeyboardInterrupt:
            proc.terminate()
            try:
                proc.wait(timeout=5)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait()
            raise
        if code != 0:
            stderr_file.seek(0)
            detail = stderr_file.read(MAX_ERROR_BYTES * 4).decode("utf-8", "replace").strip()
            raise ComposeError(f"ffmpeg exited with status {code}: {detail[-MAX_ERROR_BYTES:]}")


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        description="Composite several LiveForge streams into one multi-source layout with ffmpeg.",
    )
    parser.add_argument("--stream-key", required=True, help="Target stream key, for example live/mix")
    parser.add_argument(
        "--input",
        action="append",
        default=[],
        metavar="URL",
        help="Live input URL (rtmp://, srt://, ...); repeat 2 to 9 times",
    )
    parser.add_argument(
        "--layout", choices=LAYOUT_KINDS, default="grid", help="Composition layout (default: grid)"
    )
    parser.add_argument(
        "--switch",
        action="append",
        default=[],
        metavar="INDEX:START_MS-END_MS",
        help="Timed switch window for --layout switch; repeat once per overlay input",
    )
    parser.add_argument("--size", default=DEFAULT_SIZE, help=f"Output size (default: {DEFAULT_SIZE})")
    parser.add_argument("--fps", type=int, default=DEFAULT_FPS, help=f"Output frame rate (default: {DEFAULT_FPS})")
    parser.add_argument(
        "--pip-width", type=float, default=DEFAULT_PIP_WIDTH,
        help=f"Picture-in-picture width as a fraction of the output (default: {DEFAULT_PIP_WIDTH})",
    )
    parser.add_argument(
        "--pip-position", default=DEFAULT_PIP_POSITION,
        help=f"Picture-in-picture corner (default: {DEFAULT_PIP_POSITION})",
    )
    parser.add_argument(
        "--margin", type=int, default=DEFAULT_MARGIN,
        help=f"Picture-in-picture margin in pixels (default: {DEFAULT_MARGIN})",
    )
    parser.add_argument("--protocol", choices=("whip", "rtmp"), default="whip", help="Publish protocol (default: whip)")
    parser.add_argument(
        "--whip-url",
        default=os.environ.get("LIVEFORGE_WHIP_URL", "").strip(),
        help="WHIP base URL including /webrtc/whip (default: env LIVEFORGE_WHIP_URL)",
    )
    parser.add_argument(
        "--rtmp-url",
        default=os.environ.get("LIVEFORGE_RTMP_URL", "").strip(),
        help="RTMP base URL such as rtmp://127.0.0.1:1935 (default: env LIVEFORGE_RTMP_URL)",
    )
    parser.add_argument(
        "--token",
        default=os.environ.get("LIVEFORGE_TOKEN", "").strip(),
        help="Publish token sent as the token query parameter (default: env LIVEFORGE_TOKEN)",
    )
    parser.add_argument(
        "--video-bitrate", default=DEFAULT_VIDEO_BITRATE,
        help=f"H.264 bitrate (default: {DEFAULT_VIDEO_BITRATE})",
    )
    parser.add_argument("--audio-bitrate", default="", help="Audio bitrate (default: 64k for whip, 128k for rtmp)")
    parser.add_argument(
        "--audio-input", type=int, default=0, help="Zero-based input index whose audio track is mapped (default: 0)"
    )
    parser.add_argument("--gop", type=int, default=0, help="GOP size in frames (default: fps * 2)")
    parser.add_argument("--dry-run", action="store_true", help="Print the redacted plan without running ffmpeg")
    parser.add_argument(
        "--ffmpeg", default=os.environ.get("FFMPEG_BIN", "").strip() or "ffmpeg",
        help="ffmpeg executable (default: env FFMPEG_BIN or ffmpeg)",
    )
    return parser


def config_from_args(args: argparse.Namespace) -> Config:
    stream_key = validate_stream_key(args.stream_key)
    inputs = [str(item).strip() for item in (args.input or [])]
    if len(inputs) < 2:
        raise LayoutError(f"at least 2 --input streams are required, got {len(inputs)}")
    if len(inputs) > MAX_INPUTS:
        raise LayoutError(f"at most {MAX_INPUTS} --input streams are supported, got {len(inputs)}")
    if any(not item for item in inputs):
        raise LayoutError("--input values must not be empty")
    parse_size(args.size)
    if args.fps < 1 or args.fps > 60:
        raise LayoutError("--fps must be between 1 and 60")
    if not _BITRATE_RE.match(args.video_bitrate or ""):
        raise LayoutError("--video-bitrate must look like 2500k")
    if args.audio_bitrate and not _BITRATE_RE.match(args.audio_bitrate):
        raise LayoutError("--audio-bitrate must look like 64k")
    if not (0 <= args.audio_input < len(inputs)):
        raise LayoutError(f"invalid --audio-input {args.audio_input}: expected 0..{len(inputs) - 1}")
    if args.gop < 0:
        raise LayoutError("--gop must not be negative")
    switches = tuple(str(item).strip() for item in (args.switch or []))
    if args.layout == "switch":
        if not switches:
            raise LayoutError("--layout switch requires at least one --switch INDEX:START_MS-END_MS entry")
        parse_switches(switches, len(inputs))
    elif switches:
        raise LayoutError("--switch entries are only valid with --layout switch")
    if args.layout == "pip":
        if args.pip_position not in PIP_POSITIONS:
            raise LayoutError(
                f"invalid --pip-position {args.pip_position!r}: expected one of {', '.join(PIP_POSITIONS)}"
            )
        if not (MIN_PIP_WIDTH <= args.pip_width <= MAX_PIP_WIDTH):
            raise LayoutError(
                f"invalid --pip-width {args.pip_width!r}: must be between {MIN_PIP_WIDTH} and {MAX_PIP_WIDTH}"
            )
        if args.margin < 0:
            raise LayoutError(f"invalid --margin {args.margin}: must not be negative")
    if args.protocol == "whip" and not (args.whip_url or "").strip():
        raise LayoutError("--whip-url or LIVEFORGE_WHIP_URL is required for the whip protocol")
    if args.protocol == "rtmp" and not (args.rtmp_url or "").strip():
        raise LayoutError("--rtmp-url or LIVEFORGE_RTMP_URL is required for the rtmp protocol")
    return Config(
        stream_key=stream_key,
        inputs=tuple(inputs),
        layout=args.layout,
        protocol=args.protocol,
        rtmp_url=(args.rtmp_url or "").strip(),
        whip_url=(args.whip_url or "").strip(),
        token=(args.token or "").strip(),
        size=args.size,
        fps=args.fps,
        video_bitrate=args.video_bitrate,
        audio_bitrate=(args.audio_bitrate or "").strip(),
        audio_input=args.audio_input,
        pip_width=args.pip_width,
        pip_position=args.pip_position,
        margin=args.margin,
        switches=switches,
        gop=args.gop,
        ffmpeg=(args.ffmpeg or "").strip() or "ffmpeg",
        dry_run=bool(args.dry_run),
    )


def main(argv: Optional[Sequence[str]] = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)
    try:
        cfg = config_from_args(args)
        command = build_ffmpeg_command(cfg)
    except LayoutError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 2
    output_url = publish_url(cfg)
    if cfg.dry_run:
        print(json.dumps(dry_run_plan(cfg, command), ensure_ascii=False))
        return 0
    try:
        run_ffmpeg(command)
    except KeyboardInterrupt:
        return 130
    except ComposeError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 1
    print(json.dumps(run_stats(cfg, output_url), ensure_ascii=False))
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except KeyboardInterrupt:
        sys.exit(130)
