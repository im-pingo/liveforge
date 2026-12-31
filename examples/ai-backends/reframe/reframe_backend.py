#!/usr/bin/env python3
"""Reference vertical reframe tool for LiveForge capture clips.

LiveForge does not crop or transcode video in-process: recordings, DVR
rewind clips, snapshots, and highlight clips are produced by the external
``ffmpeg`` capture backend and stored as files. This command line tool turns
such a clip into a vertical (or any other aspect ratio) rendition with the
external ``ffmpeg`` binary:

1. Probe the source dimensions with ``ffprobe`` (or accept ``--width`` and
   ``--height``).
2. Choose a focus point. ``--focus-x``/``--focus-y`` set it directly; with
   ``--model-focus`` a few JPEG frames are extracted with ``ffmpeg`` and sent
   to an OpenAI-compatible ``/chat/completions`` endpoint, which replies with
   the subject position. Without either the crop is centered.
3. Crop the largest rectangle with the target aspect ratio around the focus
   point, scale it to the output size, and run ``ffmpeg`` to encode an H.264
   MP4. ``--dry-run`` prints the plan and command without encoding.

Examples:

    reframe_backend.py --input highlight.mp4 --output vertical.mp4
    reframe_backend.py --input highlight.mp4 --output vertical.mp4 --aspect 9:16 \\
        --model-focus --model-url http://127.0.0.1:8000/v1 --model gpt-4o-mini
    reframe_backend.py --input in.mp4 --output out.mp4 --width 1920 --height 1080 \\
        --focus-x 0.3 --dry-run

Environment variables (used as option defaults):

``OPENAI_BASE_URL``  OpenAI-compatible API root for ``--model-focus``
``OPENAI_API_KEY``   bearer token for the upstream API (never logged)
``OPENAI_MODEL``     request model (default ``gpt-4o-mini``)
``OPENAI_TIMEOUT``   upstream timeout in seconds (default 30)
``REFRAME_FFMPEG``   ffmpeg binary (default ``ffmpeg``)
``REFRAME_FFPROBE``  ffprobe binary (default ``ffprobe``)
"""

from __future__ import annotations

import argparse
import base64
import json
import math
import os
import subprocess
import sys
import urllib.error
import urllib.request
from dataclasses import dataclass
from typing import Any, Dict, List, Optional, Sequence, Tuple

MAX_FRAME_BYTES = 4 << 20
MAX_REPLY_BYTES = 1 << 20
MAX_FRAMES = 8
DEFAULT_FRAMES = 3
DEFAULT_MODEL = "gpt-4o-mini"
DEFAULT_MODEL_TIMEOUT = 30.0
DEFAULT_FRAME_TIMEOUT = 15.0
DEFAULT_PROBE_TIMEOUT = 15.0
DEFAULT_MODEL_MAX_TOKENS = 128
JPEG_MAGIC = b"\xff\xd8"

DEFAULT_PROMPT = (
    "You choose the focus point for reframing a video to a new aspect ratio. "
    "Look at the sampled frames and return only a JSON object of the form "
    '{"focus_x":0.0,"focus_y":0.5,"confidence":0.0}. '
    "focus_x is the horizontal position of the main subject from 0 (left edge) "
    "to 1 (right edge); focus_y is the vertical position from 0 (top edge) to "
    "1 (bottom edge). Use confidence between 0 and 1. When no single subject "
    "stands out, return 0.5 for both positions."
)


class ReframeError(RuntimeError):
    """Probing, frame extraction, model selection, or encoding failed."""


@dataclass
class Crop:
    width: int
    height: int
    x: int
    y: int

    def as_dict(self) -> Dict[str, int]:
        return {"width": self.width, "height": self.height, "x": self.x, "y": self.y}


@dataclass
class MediaInfo:
    width: int
    height: int
    duration: float


@dataclass
class Config:
    input_path: str
    output_path: str
    aspect: Tuple[int, int] = (9, 16)
    focus_x: Optional[float] = None
    focus_y: float = 0.5
    width: Optional[int] = None
    height: Optional[int] = None
    duration: float = 0.0
    scale: Optional[Tuple[int, int]] = None
    ffmpeg: str = "ffmpeg"
    ffprobe: str = "ffprobe"
    crf: int = 23
    preset: str = "veryfast"
    dry_run: bool = False
    model_focus: bool = False
    model_url: str = ""
    model_api_key: str = ""
    model: str = DEFAULT_MODEL
    model_timeout: float = DEFAULT_MODEL_TIMEOUT
    frames: int = DEFAULT_FRAMES
    sample_at: Optional[List[float]] = None
    prompt: str = DEFAULT_PROMPT
    frame_timeout: float = DEFAULT_FRAME_TIMEOUT
    probe_timeout: float = DEFAULT_PROBE_TIMEOUT


def parse_aspect(text: str) -> Tuple[int, int]:
    """Parse ``W:H`` into a positive integer pair."""
    parts = text.strip().split(":")
    if len(parts) != 2:
        raise ValueError(f"aspect must look like W:H, got {text!r}")
    try:
        width = int(parts[0].strip())
        height = int(parts[1].strip())
    except ValueError as exc:
        raise ValueError(f"aspect must look like W:H, got {text!r}") from exc
    if width <= 0 or height <= 0 or width > 100 or height > 100:
        raise ValueError(f"aspect values must be between 1 and 100, got {text!r}")
    return width, height


def parse_scale(text: str) -> Tuple[int, int]:
    """Parse ``WxH`` into a positive even integer pair."""
    parts = text.strip().lower().split("x")
    if len(parts) != 2:
        raise ValueError(f"scale must look like WxH, got {text!r}")
    try:
        width = int(parts[0].strip())
        height = int(parts[1].strip())
    except ValueError as exc:
        raise ValueError(f"scale must look like WxH, got {text!r}") from exc
    if width <= 0 or height <= 0 or width % 2 or height % 2:
        raise ValueError(f"scale dimensions must be positive even numbers, got {text!r}")
    return width, height


def _even(value: float) -> int:
    number = int(round(value))
    if number % 2:
        number -= 1
    return max(2, number)


def default_output_size(aspect: Tuple[int, int]) -> Tuple[int, int]:
    """Pick an even output size: 1920 long edge, 1080x1080 for square."""
    aw, ah = aspect
    if aw == ah:
        return 1080, 1080
    if aw > ah:
        return 1920, _even(1920 * ah / aw)
    return _even(1920 * aw / ah), 1920


def _clamp(value: float, low: float, high: float) -> float:
    return max(low, min(high, value))


def compute_crop(
    width: int,
    height: int,
    aspect: Tuple[int, int],
    focus_x: float = 0.5,
    focus_y: float = 0.5,
) -> Crop:
    """Return the largest crop rectangle with ``aspect`` around the focus point.

    ``focus_x`` and ``focus_y`` are normalized source coordinates (0 is the
    left/top edge, 1 the right/bottom edge) of the subject. The crop is
    centered on that point and clamped to the frame bounds.
    """
    aw, ah = aspect
    if width <= 0 or height <= 0:
        raise ValueError("source width and height must be positive")
    if aw <= 0 or ah <= 0:
        raise ValueError("aspect values must be positive")
    if not 0.0 <= focus_x <= 1.0 or not 0.0 <= focus_y <= 1.0:
        raise ValueError("focus coordinates must be between 0 and 1")
    source_ratio = width * ah
    target_ratio = height * aw
    if source_ratio == target_ratio:
        return Crop(width=width, height=height, x=0, y=0)
    if source_ratio > target_ratio:
        crop_w = _even(height * aw / ah)
        crop_w = min(crop_w, width)
        x = int(round(focus_x * width - crop_w / 2.0))
        x = int(_clamp(x, 0, width - crop_w))
        return Crop(width=crop_w, height=height, x=x, y=0)
    crop_h = _even(width * ah / aw)
    crop_h = min(crop_h, height)
    y = int(round(focus_y * height - crop_h / 2.0))
    y = int(_clamp(y, 0, height - crop_h))
    return Crop(width=width, height=crop_h, x=0, y=y)


def build_filter(crop: Crop, out_width: int, out_height: int) -> str:
    return (
        f"crop=w={crop.width}:h={crop.height}:x={crop.x}:y={crop.y},"
        f"scale=w={out_width}:h={out_height}:flags=lanczos,setsar=1"
    )


def build_ffmpeg_command(cfg: Config, filter_expr: str) -> List[str]:
    return [
        cfg.ffmpeg,
        "-hide_banner",
        "-loglevel",
        "error",
        "-nostdin",
        "-y",
        "-i",
        cfg.input_path,
        "-vf",
        filter_expr,
        "-map",
        "0:v:0",
        "-map",
        "0:a?",
        "-c:v",
        "libx264",
        "-preset",
        cfg.preset,
        "-crf",
        str(cfg.crf),
        "-pix_fmt",
        "yuv420p",
        "-c:a",
        "aac",
        "-b:a",
        "128k",
        cfg.output_path,
    ]


def build_frame_command(ffmpeg: str, input_path: str, position: float) -> List[str]:
    return [
        ffmpeg,
        "-hide_banner",
        "-loglevel",
        "error",
        "-nostdin",
        "-ss",
        f"{max(0.0, position):.3f}",
        "-i",
        input_path,
        "-frames:v",
        "1",
        "-f",
        "image2",
        "-c:v",
        "mjpeg",
        "pipe:1",
    ]


def sample_positions(duration: float, frames: int) -> List[float]:
    """Return ``frames`` timestamps at the middle of equal duration slices."""
    if frames < 1:
        raise ValueError("frames must be at least 1")
    if duration <= 0:
        return [0.0]
    return [duration * (index + 0.5) / frames for index in range(frames)]


def _run(command: List[str], timeout: Optional[float], what: str) -> subprocess.CompletedProcess:
    try:
        return subprocess.run(
            command,
            stdin=subprocess.DEVNULL,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            timeout=timeout,
            check=False,
        )
    except subprocess.TimeoutExpired as exc:
        raise ReframeError(f"{what} timed out") from exc
    except OSError as exc:
        raise ReframeError(f"{what} failed to start: {exc}") from exc


def _stderr_tail(stderr: bytes, limit: int = 400) -> str:
    text = stderr.decode("utf-8", "replace").strip()
    if not text:
        return ""
    return text.splitlines()[-1][:limit]


def probe_media(ffprobe: str, input_path: str, timeout: float = DEFAULT_PROBE_TIMEOUT) -> MediaInfo:
    command = [
        ffprobe,
        "-v",
        "error",
        "-select_streams",
        "v:0",
        "-show_entries",
        "stream=width,height:format=duration",
        "-of",
        "json",
        input_path,
    ]
    result = _run(command, timeout, "ffprobe")
    if result.returncode != 0:
        detail = _stderr_tail(result.stderr)
        raise ReframeError(f"ffprobe failed with code {result.returncode}: {detail}" if detail else f"ffprobe failed with code {result.returncode}")
    try:
        document = json.loads(result.stdout.decode("utf-8"))
    except (UnicodeDecodeError, ValueError) as exc:
        raise ReframeError("ffprobe returned invalid JSON") from exc
    if not isinstance(document, dict):
        raise ReframeError("ffprobe returned invalid JSON")
    streams = document.get("streams")
    if not isinstance(streams, list) or not streams or not isinstance(streams[0], dict):
        raise ReframeError("ffprobe found no video stream")
    width = streams[0].get("width")
    height = streams[0].get("height")
    if isinstance(width, bool) or not isinstance(width, int) or width <= 0:
        raise ReframeError("ffprobe did not report a valid width")
    if isinstance(height, bool) or not isinstance(height, int) or height <= 0:
        raise ReframeError("ffprobe did not report a valid height")
    duration = 0.0
    fmt = document.get("format")
    if isinstance(fmt, dict):
        raw = fmt.get("duration")
        try:
            value = float(raw)
        except (TypeError, ValueError):
            value = 0.0
        if math.isfinite(value) and value > 0:
            duration = value
    return MediaInfo(width=width, height=height, duration=duration)


def extract_frame(
    ffmpeg: str,
    input_path: str,
    position: float,
    timeout: float = DEFAULT_FRAME_TIMEOUT,
) -> bytes:
    command = build_frame_command(ffmpeg, input_path, position)
    result = _run(command, timeout, "frame extraction")
    if result.returncode != 0:
        detail = _stderr_tail(result.stderr)
        raise ReframeError(
            f"frame extraction failed with code {result.returncode}: {detail}"
            if detail
            else f"frame extraction failed with code {result.returncode}"
        )
    data = result.stdout
    if not data:
        raise ReframeError("frame extraction produced no data")
    if len(data) > MAX_FRAME_BYTES:
        raise ReframeError("extracted frame exceeds the size limit")
    if not data.startswith(JPEG_MAGIC):
        raise ReframeError("frame extraction did not return JPEG data")
    return data


def build_model_payload(model: str, prompt: str, frames: Sequence[bytes]) -> Dict[str, Any]:
    content: List[Dict[str, Any]] = [{"type": "text", "text": prompt}]
    for frame in frames:
        encoded = base64.b64encode(frame).decode("ascii")
        content.append({"type": "image_url", "image_url": {"url": f"data:image/jpeg;base64,{encoded}"}})
    return {
        "model": model,
        "temperature": 0,
        "max_tokens": DEFAULT_MODEL_MAX_TOKENS,
        "messages": [{"role": "user", "content": content}],
    }


def _strip_code_fence(text: str) -> str:
    stripped = text.strip()
    if not stripped.startswith("```"):
        return stripped
    lines = stripped.splitlines()
    if lines and lines[0].startswith("```"):
        lines = lines[1:]
    if lines and lines[-1].strip() == "```":
        lines = lines[:-1]
    return "\n".join(lines).strip()


def _parse_json_object(text: str) -> Dict[str, Any]:
    candidate = _strip_code_fence(text)
    try:
        value = json.loads(candidate)
    except ValueError:
        start = candidate.find("{")
        end = candidate.rfind("}")
        if start < 0 or end <= start:
            raise ValueError("model reply is not a JSON object")
        try:
            value = json.loads(candidate[start : end + 1])
        except ValueError as exc:
            raise ValueError("model reply is not valid JSON") from exc
    if not isinstance(value, dict):
        raise ValueError("model reply must be a JSON object")
    return value


def _unit_value(value: Any, name: str) -> float:
    if isinstance(value, bool):
        raise ValueError(f"{name} must be a number")
    if isinstance(value, str):
        try:
            value = float(value)
        except ValueError as exc:
            raise ValueError(f"{name} must be a number") from exc
    if not isinstance(value, (int, float)):
        raise ValueError(f"{name} must be a number")
    number = float(value)
    if not math.isfinite(number):
        raise ValueError(f"{name} must be finite")
    return _clamp(number, 0.0, 1.0)


def parse_focus_reply(content: str) -> Tuple[float, float, float]:
    """Parse ``{"focus_x", "focus_y", "confidence"}`` from a model reply."""
    document = _parse_json_object(content)
    if "focus_x" not in document:
        raise ValueError("missing focus_x")
    focus_x = _unit_value(document["focus_x"], "focus_x")
    focus_y = _unit_value(document.get("focus_y", 0.5), "focus_y")
    confidence_raw = document.get("confidence")
    confidence = 0.0 if confidence_raw is None else _unit_value(confidence_raw, "confidence")
    return focus_x, focus_y, confidence


def call_model(cfg: Config, frames: Sequence[bytes]) -> Tuple[float, float, float]:
    payload = build_model_payload(cfg.model, cfg.prompt, frames)
    headers = {"Content-Type": "application/json"}
    if cfg.model_api_key:
        headers["Authorization"] = f"Bearer {cfg.model_api_key}"
    request = urllib.request.Request(
        cfg.model_url.rstrip("/") + "/chat/completions",
        data=json.dumps(payload).encode("utf-8"),
        headers=headers,
        method="POST",
    )
    try:
        with urllib.request.urlopen(request, timeout=cfg.model_timeout) as response:
            raw = response.read(MAX_REPLY_BYTES + 1)
    except urllib.error.HTTPError as exc:
        raise ReframeError(f"model returned HTTP {exc.code}") from exc
    except TimeoutError as exc:
        raise ReframeError("model request timed out") from exc
    except urllib.error.URLError as exc:
        reason = getattr(exc, "reason", exc)
        if isinstance(reason, TimeoutError):
            raise ReframeError("model request timed out") from exc
        raise ReframeError("model request failed") from exc
    except OSError as exc:
        raise ReframeError(f"model request failed: {exc}") from exc
    if len(raw) > MAX_REPLY_BYTES:
        raise ReframeError("model reply exceeds the size limit")
    try:
        reply = json.loads(raw.decode("utf-8"))
    except (UnicodeDecodeError, ValueError) as exc:
        raise ReframeError("model returned invalid JSON") from exc
    choices = reply.get("choices") if isinstance(reply, dict) else None
    if not isinstance(choices, list) or not choices or not isinstance(choices[0], dict):
        raise ReframeError("model reply has no choices")
    message = choices[0].get("message")
    content = message.get("content") if isinstance(message, dict) else None
    if isinstance(content, list):
        content = "".join(
            part.get("text", "") for part in content if isinstance(part, dict) and isinstance(part.get("text"), str)
        )
    if not isinstance(content, str):
        raise ReframeError("model reply has no content")
    try:
        return parse_focus_reply(content)
    except ValueError as exc:
        raise ReframeError(f"invalid model reply: {exc}") from exc


def encode(cfg: Config, command: List[str]) -> None:
    result = _run(command, None, "ffmpeg")
    if result.returncode != 0:
        detail = _stderr_tail(result.stderr)
        raise ReframeError(
            f"ffmpeg failed with code {result.returncode}: {detail}"
            if detail
            else f"ffmpeg failed with code {result.returncode}"
        )


def run(cfg: Config) -> Dict[str, Any]:
    """Compute the reframe plan and encode unless ``cfg.dry_run`` is set."""
    width, height, duration = cfg.width, cfg.height, cfg.duration
    if width is None or height is None:
        info = probe_media(cfg.ffprobe, cfg.input_path, cfg.probe_timeout)
        if width is None:
            width = info.width
        if height is None:
            height = info.height
        if duration <= 0:
            duration = info.duration
    if width <= 0 or height <= 0:
        raise ReframeError("source width and height must be positive")

    focus_x = cfg.focus_x
    focus_y = cfg.focus_y
    focus_source = "fixed"
    confidence: Optional[float] = None
    sampled: List[float] = []
    if focus_x is None:
        if cfg.model_focus:
            if not cfg.model_url:
                raise ReframeError("model focus requires --model-url or OPENAI_BASE_URL")
            if cfg.sample_at:
                sampled = list(cfg.sample_at)
            else:
                sampled = sample_positions(duration, cfg.frames)
            frames = [
                extract_frame(cfg.ffmpeg, cfg.input_path, position, cfg.frame_timeout)
                for position in sampled
            ]
            focus_x, focus_y, confidence = call_model(cfg, frames)
            focus_source = "model"
        else:
            focus_x = 0.5
            focus_source = "center"

    crop = compute_crop(width, height, cfg.aspect, focus_x, focus_y)
    out_width, out_height = cfg.scale or default_output_size(cfg.aspect)
    filter_expr = build_filter(crop, out_width, out_height)
    command = build_ffmpeg_command(cfg, filter_expr)
    plan: Dict[str, Any] = {
        "input": cfg.input_path,
        "output": cfg.output_path,
        "aspect": f"{cfg.aspect[0]}:{cfg.aspect[1]}",
        "source": {"width": width, "height": height, "duration": duration},
        "crop": crop.as_dict(),
        "scale": {"width": out_width, "height": out_height},
        "filter": filter_expr,
        "focus": {
            "x": focus_x,
            "y": focus_y,
            "source": focus_source,
            "confidence": confidence,
        },
        "frames_sampled": sampled,
        "command": command,
        "dry_run": cfg.dry_run,
    }
    if not cfg.dry_run:
        encode(cfg, command)
    return plan


def _float01(text: str) -> float:
    try:
        value = float(text)
    except ValueError as exc:
        raise argparse.ArgumentTypeError(f"expected a number between 0 and 1, got {text!r}") from exc
    if not math.isfinite(value) or value < 0.0 or value > 1.0:
        raise argparse.ArgumentTypeError(f"expected a number between 0 and 1, got {text!r}")
    return value


def _nonneg_float(text: str) -> float:
    try:
        value = float(text)
    except ValueError as exc:
        raise argparse.ArgumentTypeError(f"expected a non-negative number, got {text!r}") from exc
    if not math.isfinite(value) or value < 0.0:
        raise argparse.ArgumentTypeError(f"expected a non-negative number, got {text!r}")
    return value


def _positive_float(text: str) -> float:
    value = _nonneg_float(text)
    if value <= 0.0:
        raise argparse.ArgumentTypeError(f"expected a positive number, got {text!r}")
    return value


def _positive_int(text: str) -> int:
    try:
        value = int(text)
    except ValueError as exc:
        raise argparse.ArgumentTypeError(f"expected a positive integer, got {text!r}") from exc
    if value <= 0:
        raise argparse.ArgumentTypeError(f"expected a positive integer, got {text!r}")
    return value


def _frame_count(text: str) -> int:
    value = _positive_int(text)
    if value > MAX_FRAMES:
        raise argparse.ArgumentTypeError(f"expected at most {MAX_FRAMES} frames, got {value}")
    return value


def _crf(text: str) -> int:
    try:
        value = int(text)
    except ValueError as exc:
        raise argparse.ArgumentTypeError(f"expected an integer between 0 and 51, got {text!r}") from exc
    if value < 0 or value > 51:
        raise argparse.ArgumentTypeError(f"expected an integer between 0 and 51, got {text!r}")
    return value


def _aspect_arg(text: str) -> Tuple[int, int]:
    try:
        return parse_aspect(text)
    except ValueError as exc:
        raise argparse.ArgumentTypeError(str(exc)) from exc


def _scale_arg(text: str) -> Tuple[int, int]:
    try:
        return parse_scale(text)
    except ValueError as exc:
        raise argparse.ArgumentTypeError(str(exc)) from exc


def _sample_at_arg(text: str) -> List[float]:
    values: List[float] = []
    for part in text.split(","):
        piece = part.strip()
        if not piece:
            continue
        try:
            value = float(piece)
        except ValueError as exc:
            raise argparse.ArgumentTypeError(f"expected comma separated seconds, got {text!r}") from exc
        if not math.isfinite(value) or value < 0.0:
            raise argparse.ArgumentTypeError(f"sample times must be non-negative, got {text!r}")
        values.append(value)
    if not values:
        raise argparse.ArgumentTypeError("expected at least one sample time")
    if len(values) > MAX_FRAMES:
        raise argparse.ArgumentTypeError(f"expected at most {MAX_FRAMES} sample times, got {len(values)}")
    return values


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        description="Reframe a LiveForge capture clip to another aspect ratio with ffmpeg.",
    )
    parser.add_argument("--input", required=True, help="source video path or URL")
    parser.add_argument("--output", required=True, help="output video path")
    parser.add_argument("--aspect", type=_aspect_arg, default=(9, 16), help="target aspect ratio W:H (default 9:16)")
    parser.add_argument("--focus-x", type=_float01, default=None, help="subject horizontal position 0..1")
    parser.add_argument("--focus-y", type=_float01, default=0.5, help="subject vertical position 0..1")
    parser.add_argument("--width", type=_positive_int, default=None, help="source width when probing is skipped")
    parser.add_argument("--height", type=_positive_int, default=None, help="source height when probing is skipped")
    parser.add_argument("--duration", type=_nonneg_float, default=0.0, help="source duration in seconds for frame sampling")
    parser.add_argument("--scale", type=_scale_arg, default=None, help="output size WxH (default from the aspect)")
    parser.add_argument("--ffmpeg", default=os.environ.get("REFRAME_FFMPEG", "") or "ffmpeg", help="ffmpeg binary")
    parser.add_argument("--ffprobe", default=os.environ.get("REFRAME_FFPROBE", "") or "ffprobe", help="ffprobe binary")
    parser.add_argument("--crf", type=_crf, default=23, help="libx264 CRF 0..51 (default 23)")
    parser.add_argument("--preset", default="veryfast", help="libx264 preset (default veryfast)")
    parser.add_argument("--dry-run", action="store_true", help="print the plan without encoding")
    parser.add_argument("--model-focus", action="store_true", help="choose the focus point with a vision model")
    parser.add_argument(
        "--model-url",
        default=os.environ.get("OPENAI_BASE_URL", ""),
        help="OpenAI-compatible API root for --model-focus",
    )
    parser.add_argument(
        "--model-api-key",
        default=os.environ.get("OPENAI_API_KEY", ""),
        help="bearer token for the model API",
    )
    parser.add_argument("--model", default=os.environ.get("OPENAI_MODEL", "") or DEFAULT_MODEL, help="model name")
    parser.add_argument(
        "--model-timeout",
        type=_positive_float,
        default=DEFAULT_MODEL_TIMEOUT,
        help="model timeout in seconds",
    )
    parser.add_argument("--frames", type=_frame_count, default=DEFAULT_FRAMES, help="frames sampled for the model")
    parser.add_argument("--sample-at", type=_sample_at_arg, default=None, help="comma separated sample times in seconds")
    parser.add_argument("--prompt", default=DEFAULT_PROMPT, help="prompt sent with the sampled frames")
    return parser


def config_from_args(args: argparse.Namespace) -> Config:
    timeout_env = os.environ.get("OPENAI_TIMEOUT", "").strip()
    model_timeout = args.model_timeout
    if timeout_env:
        try:
            parsed = float(timeout_env)
        except ValueError:
            parsed = 0.0
        if math.isfinite(parsed) and parsed > 0:
            model_timeout = parsed
    return Config(
        input_path=args.input,
        output_path=args.output,
        aspect=args.aspect,
        focus_x=args.focus_x,
        focus_y=args.focus_y,
        width=args.width,
        height=args.height,
        duration=args.duration,
        scale=args.scale,
        ffmpeg=args.ffmpeg,
        ffprobe=args.ffprobe,
        crf=args.crf,
        preset=args.preset,
        dry_run=args.dry_run,
        model_focus=args.model_focus,
        model_url=args.model_url,
        model_api_key=args.model_api_key,
        model=args.model,
        model_timeout=model_timeout,
        frames=args.frames,
        sample_at=args.sample_at,
        prompt=args.prompt,
    )


def main(argv: Optional[Sequence[str]] = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)
    cfg = config_from_args(args)
    try:
        plan = run(cfg)
    except ReframeError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 1
    print(json.dumps(plan, indent=2))
    return 0


if __name__ == "__main__":
    sys.exit(main())
