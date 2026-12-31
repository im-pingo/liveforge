#!/usr/bin/env python3
"""Reference AI participant publisher for LiveForge streams.

An "AI participant" is an ordinary publisher whose audio comes from a
text-to-speech backend and whose video is an avatar image, an avatar video
loop, or a solid color. This command line tool turns a script into one audio
program, then hands it to an external ``ffmpeg`` that publishes to LiveForge
over WHIP (``POST /webrtc/whip/{stream_key}``) or, when the ffmpeg build has
no whip muxer, over RTMP.

Steps:

1. Read the script from ``--script-file`` (plain text lines or a JSON
   ``{"lines": [...]}`` document) or from ``--text``.
2. Ask the dub backend contract (``POST /dub``) for a 16-bit mono WAV clip per
   line and join the clips with short pauses into one program.
3. Publish the program with ffmpeg: an avatar image is looped with
   ``-loop 1``, an avatar video with ``-stream_loop -1``, and without either
   a solid ``color`` source is generated. ``--loop`` repeats the program for
   24x7 output.

``--dry-run`` validates the script and prints the redacted ffmpeg command
without calling the TTS backend or ffmpeg.

Examples:

    avatar_publisher.py --stream-key live/agent --text "Hello viewers" \\
        --tts-url http://127.0.0.1:9300 \\
        --whip-url http://127.0.0.1:8443/webrtc/whip --token "$TOKEN"
    avatar_publisher.py --stream-key live/agent --script-file script.json \\
        --image avatar.png --tts-url http://dub-backend:9300 \\
        --protocol rtmp --rtmp-url rtmp://liveforge:1935 --loop

Environment variables (used as option defaults):

``TTS_BACKEND_URL``    dub backend base URL for ``--tts-url``
``LIVEFORGE_WHIP_URL`` WHIP base URL including ``/webrtc/whip`` for ``--whip-url``
``LIVEFORGE_RTMP_URL`` RTMP base URL such as ``rtmp://127.0.0.1:1935`` for ``--rtmp-url``
``LIVEFORGE_TOKEN``    publish token passed as the ``token`` query parameter (never logged)
``FFMPEG_BIN``         ffmpeg executable (default ``ffmpeg``)
``AVATAR_WORK_DIR``    directory for the assembled program WAV
``AVATAR_LANGUAGE``    TTS language for ``--language``
``AVATAR_VOICE``       TTS voice for ``--voice``
"""

from __future__ import annotations

import argparse
import io
import json
import os
import re
import subprocess
import sys
import tempfile
import urllib.error
import urllib.parse
import urllib.request
import wave
from dataclasses import dataclass
from typing import Any, List, Optional, Sequence, Tuple, Union

MAX_LINES = 200
MAX_TEXT_BYTES = 1024
MAX_VOICE_BYTES = 64
MAX_PAUSE_MS = 10000
MAX_STREAM_KEY_BYTES = 256
MAX_ERROR_BYTES = 512
MAX_TTS_BYTES = 8 << 20
DEFAULT_PAUSE_MS = 500
DEFAULT_SIZE = "1280x720"
DEFAULT_FPS = 25
DEFAULT_VIDEO_BITRATE = "2500k"
DEFAULT_COLOR = "0x101820"
DEFAULT_TIMEOUT = 30.0
DEFAULT_WHIP_AUDIO_BITRATE = "64k"
DEFAULT_RTMP_AUDIO_BITRATE = "128k"

_SIZE_RE = re.compile(r"^[1-9]\d{1,4}x[1-9]\d{1,4}$")
_BITRATE_RE = re.compile(r"^\d+[kKmM]?$")
_COLOR_RE = re.compile(r"^(0x[0-9a-fA-F]{6}|[A-Za-z]+)$")


class AvatarError(RuntimeError):
    """Script, TTS, WAV, or ffmpeg publication failed."""


@dataclass(frozen=True)
class ScriptLine:
    text: str
    voice: str = ""
    pause_ms: int = DEFAULT_PAUSE_MS


@dataclass(frozen=True)
class Config:
    stream_key: str
    protocol: str = "whip"
    whip_url: str = ""
    rtmp_url: str = ""
    token: str = ""
    tts_url: str = ""
    language: str = ""
    voice: str = ""
    image: str = ""
    video: str = ""
    size: str = DEFAULT_SIZE
    fps: int = DEFAULT_FPS
    video_bitrate: str = DEFAULT_VIDEO_BITRATE
    audio_bitrate: str = ""
    color: str = DEFAULT_COLOR
    loop: bool = False
    dry_run: bool = False
    tts_timeout: float = DEFAULT_TIMEOUT
    pause_ms: int = DEFAULT_PAUSE_MS
    ffmpeg: str = "ffmpeg"
    work_dir: str = ""


def _optional_text(value: Any, limit: int, name: str) -> str:
    if value is None:
        return ""
    if not isinstance(value, str):
        raise AvatarError(f"{name} must be a string")
    cleaned = value.strip()
    if len(cleaned.encode("utf-8")) > limit:
        raise AvatarError(f"{name} must be at most {limit} bytes")
    return cleaned


def parse_script(text: str, default_pause_ms: int = DEFAULT_PAUSE_MS) -> List[ScriptLine]:
    """Parse plain text lines or a JSON ``{"lines": [...]}`` script."""
    cleaned = text.lstrip("﻿")
    if not cleaned.strip():
        raise AvatarError("script has no lines")
    lines: List[ScriptLine] = []
    if cleaned.lstrip().startswith("{"):
        try:
            document = json.loads(cleaned)
        except ValueError as exc:
            raise AvatarError(f"invalid script JSON: {exc}") from exc
        if not isinstance(document, dict) or set(document) - {"lines"}:
            raise AvatarError("script JSON must be an object with only a lines field")
        raw_lines = document.get("lines")
        if not isinstance(raw_lines, list) or not raw_lines:
            raise AvatarError("script has no lines")
        if len(raw_lines) > MAX_LINES:
            raise AvatarError(f"script has more than {MAX_LINES} lines")
        for index, item in enumerate(raw_lines):
            label = f"lines[{index}]"
            if isinstance(item, str):
                entry = {"text": item}
            elif isinstance(item, dict):
                unknown = set(item) - {"text", "voice", "pause_ms"}
                if unknown:
                    raise AvatarError(f"{label} has unknown field {sorted(unknown)[0]}")
                entry = item
            else:
                raise AvatarError(f"{label} must be a string or an object")
            lines.append(_parse_line(entry, label, default_pause_ms))
        return lines
    for index, raw in enumerate(cleaned.splitlines()):
        stripped = raw.strip()
        if not stripped:
            continue
        lines.append(_parse_line({"text": stripped}, f"line {index + 1}", default_pause_ms))
    if not lines:
        raise AvatarError("script has no lines")
    if len(lines) > MAX_LINES:
        raise AvatarError(f"script has more than {MAX_LINES} lines")
    return lines


def _parse_line(entry: dict, label: str, default_pause_ms: int) -> ScriptLine:
    text = entry.get("text")
    if not isinstance(text, str) or not text.strip():
        raise AvatarError(f"{label} text must be a non-blank string")
    text = text.strip()
    if len(text.encode("utf-8")) > MAX_TEXT_BYTES:
        raise AvatarError(f"{label} text must be at most {MAX_TEXT_BYTES} bytes")
    voice = _optional_text(entry.get("voice"), MAX_VOICE_BYTES, f"{label} voice")
    pause_ms = entry.get("pause_ms", default_pause_ms)
    if isinstance(pause_ms, bool) or not isinstance(pause_ms, int):
        raise AvatarError(f"{label} pause_ms must be an integer")
    if pause_ms < 0 or pause_ms > MAX_PAUSE_MS:
        raise AvatarError(f"{label} pause_ms must be between 0 and {MAX_PAUSE_MS}")
    return ScriptLine(text=text, voice=voice, pause_ms=pause_ms)


def read_clip(data: bytes) -> Tuple[int, bytes]:
    """Return ``(sample_rate, frames)`` for a 16-bit mono PCM WAV clip."""
    try:
        with wave.open(io.BytesIO(data), "rb") as handle:
            channels = handle.getnchannels()
            width = handle.getsampwidth()
            rate = handle.getframerate()
            frames = handle.readframes(handle.getnframes())
    except (wave.Error, EOFError) as exc:
        raise AvatarError("TTS backend returned an invalid WAV clip") from exc
    if channels != 1 or width != 2:
        raise AvatarError("TTS backend must return 16-bit mono PCM WAV")
    if rate <= 0:
        raise AvatarError("TTS backend returned an invalid sample rate")
    return rate, frames


def build_program(
    clips: Sequence[bytes], pause_ms: Union[int, Sequence[int]]
) -> Tuple[bytes, int]:
    """Join WAV clips with silence pauses into one 16-bit mono program."""
    if not clips:
        raise AvatarError("no audio clips to assemble")
    parsed = [read_clip(clip) for clip in clips]
    rate = parsed[0][0]
    if any(clip_rate != rate for clip_rate, _ in parsed):
        raise AvatarError("TTS clips use different sample rates")
    if isinstance(pause_ms, (list, tuple)):
        pauses = list(pause_ms)
        if len(pauses) != len(parsed) - 1:
            raise AvatarError("pause list must have one entry between clips")
    else:
        pauses = [pause_ms] * (len(parsed) - 1)
    for pause in pauses:
        if isinstance(pause, bool) or not isinstance(pause, int) or pause < 0 or pause > MAX_PAUSE_MS:
            raise AvatarError(f"pause_ms must be between 0 and {MAX_PAUSE_MS}")
    buffer = io.BytesIO()
    total_samples = 0
    with wave.open(buffer, "wb") as handle:
        handle.setnchannels(1)
        handle.setsampwidth(2)
        handle.setframerate(rate)
        for index, (_, frames) in enumerate(parsed):
            handle.writeframes(frames)
            total_samples += len(frames) // 2
            if index < len(pauses):
                silence = b"\x00\x00" * (rate * pauses[index] // 1000)
                handle.writeframes(silence)
                total_samples += len(silence) // 2
    duration_ms = total_samples * 1000 // rate
    return buffer.getvalue(), duration_ms


def request_tts(
    backend_url: str, text: str, language: str, voice: str, timeout: float
) -> bytes:
    """Ask the dub backend contract for one line's WAV clip."""
    payload: dict = {"text": text}
    if language:
        payload["language"] = language
    if voice:
        payload["voice"] = voice
    body = json.dumps(payload, ensure_ascii=False).encode("utf-8")
    request = urllib.request.Request(
        backend_url.rstrip("/") + "/dub",
        data=body,
        headers={"Content-Type": "application/json", "Accept": "audio/wav"},
        method="POST",
    )
    try:
        with urllib.request.urlopen(request, timeout=timeout) as response:
            data = response.read(MAX_TTS_BYTES + 1)
    except urllib.error.HTTPError as exc:
        raise AvatarError(f"TTS backend returned HTTP {exc.code}") from exc
    except (urllib.error.URLError, TimeoutError, OSError) as exc:
        raise AvatarError(f"TTS request failed: {exc}") from exc
    if len(data) > MAX_TTS_BYTES:
        raise AvatarError("TTS backend reply is too large")
    return data


def validate_stream_key(stream_key: str) -> str:
    key = stream_key.strip().strip("/")
    if not key:
        raise AvatarError("stream key is required")
    if len(key.encode("utf-8")) > MAX_STREAM_KEY_BYTES:
        raise AvatarError(f"stream key must be at most {MAX_STREAM_KEY_BYTES} bytes")
    if any(ch.isspace() for ch in key) or "?" in key or "#" in key:
        raise AvatarError("stream key must not contain whitespace, '?', or '#'")
    return key


def publish_url(cfg: Config) -> str:
    """Build the WHIP or RTMP publish URL, including ``?token=`` when set."""
    key = validate_stream_key(cfg.stream_key)
    if cfg.protocol == "whip":
        base = cfg.whip_url.strip().rstrip("/")
        if not base:
            raise AvatarError("--whip-url or LIVEFORGE_WHIP_URL is required for the whip protocol")
    elif cfg.protocol == "rtmp":
        base = cfg.rtmp_url.strip().rstrip("/")
        if not base:
            raise AvatarError("--rtmp-url or LIVEFORGE_RTMP_URL is required for the rtmp protocol")
    else:
        raise AvatarError(f"unsupported protocol {cfg.protocol!r}")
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


def build_ffmpeg_command(
    cfg: Config,
    audio_path: str,
    image: str = "",
    video: str = "",
    output_url: str = "",
) -> List[str]:
    """Build the ffmpeg argument list that publishes the program."""
    image = image or cfg.image
    video = video or cfg.video
    if image and video:
        raise AvatarError("use either an avatar image or an avatar video, not both")
    command: List[str] = [cfg.ffmpeg, "-hide_banner", "-loglevel", "warning", "-nostdin"]
    if image:
        command += ["-re", "-loop", "1", "-framerate", str(cfg.fps), "-i", image]
    elif video:
        command += ["-re", "-stream_loop", "-1", "-i", video]
    else:
        command += [
            "-re", "-f", "lavfi", "-i",
            f"color=c={cfg.color}:s={cfg.size}:r={cfg.fps}",
        ]
    if cfg.loop:
        command += ["-re", "-stream_loop", "-1", "-i", audio_path]
    else:
        command += ["-re", "-i", audio_path]
    command += ["-map", "0:v:0", "-map", "1:a:0"]
    gop = max(1, cfg.fps * 2)
    command += [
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
    ]
    if cfg.protocol == "whip":
        audio_codec = ["-c:a", "libopus"]
        default_audio_bitrate = DEFAULT_WHIP_AUDIO_BITRATE
    else:
        audio_codec = ["-c:a", "aac"]
        default_audio_bitrate = DEFAULT_RTMP_AUDIO_BITRATE
    command += audio_codec + [
        "-b:a", cfg.audio_bitrate or default_audio_bitrate,
        "-ar", "48000", "-ac", "2",
    ]
    if not cfg.loop:
        command.append("-shortest")
    command += ["-f", "whip" if cfg.protocol == "whip" else "flv"]
    command.append(output_url or publish_url(cfg))
    return command


def dry_run_plan(cfg: Config, lines: Sequence[ScriptLine]) -> dict:
    url = publish_url(cfg)
    audio_path = os.path.join(cfg.work_dir or "<work>", "program.wav")
    command = build_ffmpeg_command(
        cfg, audio_path, cfg.image, cfg.video, redact_url(url)
    )
    return {
        "stream_key": cfg.stream_key,
        "protocol": cfg.protocol,
        "output_url": redact_url(url),
        "lines": len(lines),
        "loop": cfg.loop,
        "dry_run": True,
        "command": command,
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
            raise AvatarError(f"failed to start ffmpeg: {exc}") from exc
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
            raise AvatarError(f"ffmpeg exited with status {code}: {detail[-MAX_ERROR_BYTES:]}")


def publish(cfg: Config, lines: Sequence[ScriptLine], work_dir: str) -> dict:
    clips = [
        request_tts(cfg.tts_url, line.text, cfg.language, line.voice, cfg.tts_timeout)
        for line in lines
    ]
    program, duration_ms = build_program(clips, [line.pause_ms for line in lines[:-1]])
    os.makedirs(work_dir, exist_ok=True)
    audio_path = os.path.join(work_dir, "program.wav")
    with open(audio_path, "wb") as handle:
        handle.write(program)
    command = build_ffmpeg_command(cfg, audio_path, cfg.image, cfg.video)
    run_ffmpeg(command)
    return {
        "stream_key": cfg.stream_key,
        "protocol": cfg.protocol,
        "output_url": redact_url(publish_url(cfg)),
        "lines": len(lines),
        "duration_ms": duration_ms,
        "loop": cfg.loop,
    }


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        description="Publish an AI-generated audio/video program as a LiveForge participant.",
    )
    parser.add_argument("--stream-key", required=True, help="Target stream key, for example live/agent")
    parser.add_argument("--script-file", default="", help="Plain text or JSON script file")
    parser.add_argument("--text", default=None, help="Inline script text instead of --script-file")
    parser.add_argument(
        "--tts-url",
        default=os.environ.get("TTS_BACKEND_URL", "").strip(),
        help="Dub backend base URL serving POST /dub (default: env TTS_BACKEND_URL)",
    )
    parser.add_argument("--language", default=os.environ.get("AVATAR_LANGUAGE", "").strip(), help="TTS language")
    parser.add_argument("--voice", default=os.environ.get("AVATAR_VOICE", "").strip(), help="TTS voice")
    parser.add_argument(
        "--protocol", choices=("whip", "rtmp"), default="whip", help="Publish protocol (default: whip)"
    )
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
    parser.add_argument("--image", default="", help="Avatar still image looped under the program")
    parser.add_argument("--video", default="", help="Avatar video looped under the program")
    parser.add_argument("--size", default=DEFAULT_SIZE, help=f"Generated video size (default: {DEFAULT_SIZE})")
    parser.add_argument("--fps", type=int, default=DEFAULT_FPS, help=f"Frame rate (default: {DEFAULT_FPS})")
    parser.add_argument("--video-bitrate", default=DEFAULT_VIDEO_BITRATE, help=f"H.264 bitrate (default: {DEFAULT_VIDEO_BITRATE})")
    parser.add_argument("--audio-bitrate", default="", help="Audio bitrate (default: 64k for whip, 128k for rtmp)")
    parser.add_argument("--color", default=DEFAULT_COLOR, help=f"Synthetic video color (default: {DEFAULT_COLOR})")
    parser.add_argument("--pause-ms", type=int, default=DEFAULT_PAUSE_MS, help=f"Pause between lines (default: {DEFAULT_PAUSE_MS})")
    parser.add_argument("--timeout", type=float, default=DEFAULT_TIMEOUT, help="TTS HTTP timeout in seconds")
    parser.add_argument("--loop", action="store_true", help="Repeat the program continuously (24x7)")
    parser.add_argument("--dry-run", action="store_true", help="Print the redacted plan without TTS or ffmpeg")
    parser.add_argument("--ffmpeg", default=os.environ.get("FFMPEG_BIN", "").strip() or "ffmpeg", help="ffmpeg executable (default: env FFMPEG_BIN or ffmpeg)")
    parser.add_argument(
        "--work-dir",
        default=os.environ.get("AVATAR_WORK_DIR", "").strip(),
        help="Directory for the assembled program WAV (default: a temporary directory)",
    )
    return parser


def config_from_args(args: argparse.Namespace) -> Config:
    stream_key = validate_stream_key(args.stream_key)
    has_text = args.text is not None
    has_script = bool(args.script_file.strip())
    if has_text and has_script:
        raise AvatarError("--text and --script-file are mutually exclusive")
    if not has_text and not has_script:
        raise AvatarError("one of --script-file or --text is required")
    tts_url = (args.tts_url or "").strip().rstrip("/")
    if not tts_url:
        raise AvatarError("--tts-url or TTS_BACKEND_URL is required")
    if args.protocol == "whip" and not (args.whip_url or "").strip():
        raise AvatarError("--whip-url or LIVEFORGE_WHIP_URL is required for the whip protocol")
    if args.protocol == "rtmp" and not (args.rtmp_url or "").strip():
        raise AvatarError("--rtmp-url or LIVEFORGE_RTMP_URL is required for the rtmp protocol")
    if args.fps < 1 or args.fps > 60:
        raise AvatarError("--fps must be between 1 and 60")
    if not _SIZE_RE.match(args.size):
        raise AvatarError("--size must look like 1280x720")
    if not _BITRATE_RE.match(args.video_bitrate):
        raise AvatarError("--video-bitrate must look like 2500k")
    if args.audio_bitrate and not _BITRATE_RE.match(args.audio_bitrate):
        raise AvatarError("--audio-bitrate must look like 64k")
    if not _COLOR_RE.match(args.color):
        raise AvatarError("--color must be a color name or 0xRRGGBB")
    if args.pause_ms < 0 or args.pause_ms > MAX_PAUSE_MS:
        raise AvatarError(f"--pause-ms must be between 0 and {MAX_PAUSE_MS}")
    if args.timeout <= 0:
        raise AvatarError("--timeout must be positive")
    image = (args.image or "").strip()
    video = (args.video or "").strip()
    if image and video:
        raise AvatarError("use either --image or --video, not both")
    if image and not os.path.isfile(image):
        raise AvatarError(f"avatar image not found: {image}")
    if video and not os.path.isfile(video):
        raise AvatarError(f"avatar video not found: {video}")
    return Config(
        stream_key=stream_key,
        protocol=args.protocol,
        whip_url=(args.whip_url or "").strip(),
        rtmp_url=(args.rtmp_url or "").strip(),
        token=(args.token or "").strip(),
        tts_url=tts_url,
        language=(args.language or "").strip(),
        voice=(args.voice or "").strip(),
        image=image,
        video=video,
        size=args.size,
        fps=args.fps,
        video_bitrate=args.video_bitrate,
        audio_bitrate=(args.audio_bitrate or "").strip(),
        color=args.color,
        loop=bool(args.loop),
        dry_run=bool(args.dry_run),
        tts_timeout=args.timeout,
        pause_ms=args.pause_ms,
        ffmpeg=(args.ffmpeg or "").strip() or "ffmpeg",
        work_dir=(args.work_dir or "").strip(),
    )


def load_script_text(args: argparse.Namespace) -> str:
    if args.text is not None:
        return args.text
    path = args.script_file.strip()
    try:
        with open(path, "r", encoding="utf-8") as handle:
            return handle.read(MAX_TEXT_BYTES * (MAX_LINES + 1))
    except OSError as exc:
        raise AvatarError(f"cannot read script file: {exc}") from exc


def main(argv: Optional[Sequence[str]] = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)
    try:
        cfg = config_from_args(args)
        lines = parse_script(load_script_text(args), cfg.pause_ms)
    except AvatarError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 2
    if cfg.dry_run:
        print(json.dumps(dry_run_plan(cfg, lines), ensure_ascii=False))
        return 0
    temp_dir: Optional[str] = None
    work_dir = cfg.work_dir
    if not work_dir:
        temp_dir = tempfile.mkdtemp(prefix="liveforge-avatar-")
        work_dir = temp_dir
    try:
        try:
            stats = publish(cfg, lines, work_dir)
        except KeyboardInterrupt:
            return 130
        except AvatarError as exc:
            print(f"error: {exc}", file=sys.stderr)
            return 1
        print(json.dumps(stats, ensure_ascii=False))
        return 0
    finally:
        if temp_dir:
            for name in os.listdir(temp_dir):
                try:
                    os.remove(os.path.join(temp_dir, name))
                except OSError:
                    pass
            try:
                os.rmdir(temp_dir)
            except OSError:
                pass


if __name__ == "__main__":
    try:
        sys.exit(main())
    except KeyboardInterrupt:
        sys.exit(130)
