#!/usr/bin/env python3
"""Reference companion-stream publisher for LiveForge dubbed renditions.

Polls the LiveForge transcript API for one primary stream, turns every new
segment into speech through the dub backend (``POST /dub`` -> WAV), resamples
it to 16 kHz mono PCM, schedules it on the primary stream's media timeline,
and pipes a continuous audio track (silence between segments) to an external
``ffmpeg`` subprocess that publishes the companion stream
``<stream_key><suffix><language>`` (for example ``live/demo@dub-ja``) to the
RTMP listener. LiveForge advertises publishing companions as HLS audio
renditions when ``http_stream.dubs`` is enabled.

The companion timeline starts at the first transcript segment's ``start_ms``
and advances in real time, so the companion's timestamps line up with the
primary stream's media timestamps. When the primary stream restarts its
transcript timestamps fall back near zero; a segment far behind the current
timeline restarts the companion from the new timeline.

Environment variables:

``DUB_SOURCE_KEY``            primary stream key (default ``live/demo``)
``DUB_LANGUAGE``              companion language tag (default ``ja``)
``DUB_API_BASE``              LiveForge API base URL (default http://liveforge:8090)
``DUB_API_TOKEN``             optional API bearer token (never logged)
``DUB_RTMP_BASE``             RTMP base URL (default rtmp://liveforge:1935)
``DUB_SUFFIX``                companion suffix (default ``@dub-``)
``DUB_BACKEND_URL``           dub backend base URL (default http://dub-backend:9300)
``DUB_VOICE``                 optional TTS voice override
``DUB_FFMPEG``                ffmpeg binary (default ``ffmpeg``)
``DUB_POLL_INTERVAL``         transcript poll interval in seconds (default 1)
``DUB_SAMPLE_RATE``           PCM sample rate fed to ffmpeg (default 16000)
``DUB_CHUNK_MS``              PCM chunk duration in milliseconds (default 20)
``DUB_AAC_BITRATE``           AAC bitrate (default ``64k``)
``DUB_QUERY_LIMIT``           segments requested per poll (default 50)
``DUB_START_OFFSET_MS``       extra offset added to the first timeline anchor (default 0)
``DUB_RESET_TOLERANCE_MS``    how far behind the timeline a segment may be before it is
                              treated as a new primary timeline (default 30000)
"""

from __future__ import annotations

import array
import io
import json
import logging
import os
import signal
import subprocess
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
import wave
from dataclasses import dataclass
from typing import Any, Callable, Dict, List, Optional, Tuple

SILENCE_SAMPLE = 0
BYTES_PER_SAMPLE = 2


@dataclass
class Config:
    source_key: str = "live/demo"
    language: str = "ja"
    api_base: str = "http://liveforge:8090"
    api_token: str = ""
    rtmp_base: str = "rtmp://liveforge:1935"
    suffix: str = "@dub-"
    backend_url: str = "http://dub-backend:9300"
    voice: str = ""
    ffmpeg: str = "ffmpeg"
    poll_interval: float = 1.0
    sample_rate: int = 16000
    chunk_ms: int = 20
    aac_bitrate: str = "64k"
    query_limit: int = 50
    start_offset_ms: int = 0
    reset_tolerance_ms: int = 30000

    @classmethod
    def from_env(cls, env: Optional[Dict[str, str]] = None) -> "Config":
        env = os.environ if env is None else env

        def text(name: str, default: str) -> str:
            value = env.get(name, "")
            return value.strip() if value.strip() else default

        def number(name: str, default, cast):
            raw = env.get(name, "").strip()
            if not raw:
                return default
            try:
                return cast(raw)
            except ValueError as exc:
                raise ValueError(f"{name} must be a number, got {raw!r}") from exc

        poll_interval = number("DUB_POLL_INTERVAL", 1.0, float)
        sample_rate = number("DUB_SAMPLE_RATE", 16000, int)
        chunk_ms = number("DUB_CHUNK_MS", 20, int)
        query_limit = number("DUB_QUERY_LIMIT", 50, int)
        start_offset_ms = number("DUB_START_OFFSET_MS", 0, int)
        reset_tolerance_ms = number("DUB_RESET_TOLERANCE_MS", 30000, int)
        if poll_interval <= 0:
            raise ValueError("DUB_POLL_INTERVAL must be positive")
        if sample_rate < 8000 or sample_rate > 48000:
            raise ValueError("DUB_SAMPLE_RATE must be between 8000 and 48000")
        if chunk_ms < 10 or chunk_ms > 1000 or (sample_rate * chunk_ms) % 1000 != 0:
            raise ValueError("DUB_CHUNK_MS must be 10-1000 and align with DUB_SAMPLE_RATE")
        if query_limit < 1 or query_limit > 1000:
            raise ValueError("DUB_QUERY_LIMIT must be between 1 and 1000")
        if start_offset_ms < 0:
            raise ValueError("DUB_START_OFFSET_MS must not be negative")
        if reset_tolerance_ms < 0:
            raise ValueError("DUB_RESET_TOLERANCE_MS must not be negative")
        return cls(
            source_key=text("DUB_SOURCE_KEY", "live/demo"),
            language=canonical_language(text("DUB_LANGUAGE", "ja")),
            api_base=text("DUB_API_BASE", "http://liveforge:8090").rstrip("/"),
            api_token=env.get("DUB_API_TOKEN", "").strip(),
            rtmp_base=text("DUB_RTMP_BASE", "rtmp://liveforge:1935").rstrip("/"),
            suffix=text("DUB_SUFFIX", "@dub-"),
            backend_url=text("DUB_BACKEND_URL", "http://dub-backend:9300").rstrip("/"),
            voice=text("DUB_VOICE", ""),
            ffmpeg=text("DUB_FFMPEG", "ffmpeg"),
            poll_interval=poll_interval,
            sample_rate=sample_rate,
            chunk_ms=chunk_ms,
            aac_bitrate=text("DUB_AAC_BITRATE", "64k"),
            query_limit=query_limit,
            start_offset_ms=start_offset_ms,
            reset_tolerance_ms=reset_tolerance_ms,
        )


class PublisherError(RuntimeError):
    """A transcript poll, dub request, or ffmpeg publish step failed."""


def _is_ascii_alpha(value: str) -> bool:
    return value != "" and all(("a" <= c <= "z") or ("A" <= c <= "Z") for c in value)


def _is_ascii_alnum(value: str) -> bool:
    return value != "" and all(("a" <= c <= "z") or ("A" <= c <= "Z") or ("0" <= c <= "9") for c in value)


def canonical_language(raw: str) -> str:
    """Canonicalize a BCP-47-like language tag the way LiveForge does.

    The first subtag is lowercase, 4-letter subtags are TitleCase scripts,
    2-letter subtags are UPPERCASE regions, and other subtags are lowercase.
    """
    trimmed = raw.strip()
    if not trimmed or len(trimmed) > 35:
        raise ValueError(f"invalid language tag {raw!r}")
    parts = trimmed.split("-")
    if not parts or len(parts) > 8:
        raise ValueError(f"invalid language tag {raw!r}")
    out: List[str] = []
    for index, part in enumerate(parts):
        if not part or len(part) > 8 or not _is_ascii_alnum(part):
            raise ValueError(f"invalid language tag {raw!r}")
        if index == 0:
            if len(part) < 2 or not _is_ascii_alpha(part):
                raise ValueError(f"invalid language tag {raw!r}")
            out.append(part.lower())
        elif len(part) == 4 and _is_ascii_alpha(part):
            out.append(part[:1].upper() + part[1:].lower())
        elif len(part) == 2 and _is_ascii_alpha(part):
            out.append(part.upper())
        else:
            out.append(part.lower())
    tag = "-".join(out)
    if tag == "und":
        raise ValueError(f"invalid language tag {raw!r}")
    return tag


def companion_stream_key(cfg: Config) -> str:
    return f"{cfg.source_key}{cfg.suffix}{cfg.language}"


def companion_url(cfg: Config) -> str:
    return f"{cfg.rtmp_base}/{companion_stream_key(cfg)}"


class DubScheduler:
    """Schedules PCM clips on a continuous mono 16-bit timeline.

    ``position_ms`` is the media time of the next chunk. A clip scheduled
    before the current position plays immediately. A newer clip that starts
    inside a still-playing clip truncates the older one so a later segment
    never resumes mid-sentence after an interruption.
    """

    def __init__(self, start_ms: int, sample_rate: int = 16000, chunk_ms: int = 20):
        if sample_rate <= 0 or chunk_ms <= 0 or (sample_rate * chunk_ms) % 1000 != 0:
            raise ValueError("sample_rate and chunk_ms must produce whole samples per chunk")
        self.sample_rate = sample_rate
        self.chunk_ms = chunk_ms
        self.chunk_samples = sample_rate * chunk_ms // 1000
        self.chunk_bytes = self.chunk_samples * BYTES_PER_SAMPLE
        self.position_ms = int(start_ms)
        self._clips: List[List[Any]] = []  # [start_ms, pcm bytes]
        self._silence = bytes(self.chunk_bytes)

    @property
    def pending(self) -> int:
        return len(self._clips)

    def _clip_end_ms(self, clip: List[Any]) -> float:
        return clip[0] + len(clip[1]) / BYTES_PER_SAMPLE * 1000.0 / self.sample_rate

    def schedule(self, start_ms: int, pcm: bytes) -> None:
        if len(pcm) % BYTES_PER_SAMPLE != 0:
            pcm = pcm[: len(pcm) - (len(pcm) % BYTES_PER_SAMPLE)]
        if not pcm:
            return
        start_ms = int(start_ms)
        if start_ms < self.position_ms:
            start_ms = self.position_ms
        kept: List[List[Any]] = []
        for clip in self._clips:
            clip_start = clip[0]
            if clip_start == start_ms:
                continue
            if clip_start < start_ms < self._clip_end_ms(clip):
                cut_ms = start_ms - clip_start
                cut_bytes = int(cut_ms * self.sample_rate / 1000.0) * BYTES_PER_SAMPLE
                clip[1] = clip[1][:cut_bytes]
            if self._clip_end_ms(clip) > self.position_ms:
                kept.append(clip)
        kept.append([start_ms, pcm])
        self._clips = kept

    def _active_clip(self) -> Optional[List[Any]]:
        active: Optional[List[Any]] = None
        for clip in self._clips:
            if clip[0] <= self.position_ms < self._clip_end_ms(clip):
                if active is None or clip[0] >= active[0]:
                    active = clip
        return active

    def next_chunk(self) -> bytes:
        """Return the next chunk of PCM and advance the timeline."""
        position = self.position_ms
        clip = self._active_clip()
        self._clips = [c for c in self._clips if self._clip_end_ms(c) > position + self.chunk_ms]
        self.position_ms = position + self.chunk_ms
        if clip is None:
            return self._silence
        offset_ms = position - clip[0]
        offset_bytes = int(offset_ms * self.sample_rate / 1000.0) * BYTES_PER_SAMPLE
        chunk = clip[1][offset_bytes : offset_bytes + self.chunk_bytes]
        if len(chunk) < self.chunk_bytes:
            chunk = chunk + bytes(self.chunk_bytes - len(chunk))
        return chunk


def decode_wav(data: bytes) -> Tuple[int, int, bytes]:
    """Decode a 16-bit PCM WAV file into (sample_rate, channels, pcm bytes)."""
    try:
        with wave.open(io.BytesIO(data), "rb") as reader:
            channels = reader.getnchannels()
            width = reader.getsampwidth()
            rate = reader.getframerate()
            pcm = reader.readframes(reader.getnframes())
    except (wave.Error, EOFError) as exc:
        raise PublisherError(f"invalid WAV audio: {exc}") from exc
    if width != 2:
        raise PublisherError(f"WAV audio must be 16-bit PCM, got {width * 8}-bit")
    if channels < 1 or channels > 8:
        raise PublisherError(f"unsupported WAV channel count {channels}")
    if rate < 8000 or rate > 96000:
        raise PublisherError(f"unsupported WAV sample rate {rate}")
    return rate, channels, pcm


def to_mono_pcm16(pcm: bytes, channels: int) -> bytes:
    if channels == 1:
        return pcm
    samples = array.array("h")
    samples.frombytes(pcm[: len(pcm) - (len(pcm) % (BYTES_PER_SAMPLE * channels))])
    if sys.byteorder != "little":
        samples.byteswap()
    frames = len(samples) // channels
    mono = array.array("h", [0]) * frames
    for frame in range(frames):
        base = frame * channels
        total = 0
        for channel in range(channels):
            total += samples[base + channel]
        mono[frame] = int(round(total / channels))
    if sys.byteorder != "little":
        mono.byteswap()
    return mono.tobytes()


def resample_pcm16(pcm: bytes, src_rate: int, dst_rate: int) -> bytes:
    """Linearly resample mono 16-bit PCM between two sample rates."""
    if src_rate == dst_rate:
        return pcm
    src = array.array("h")
    src.frombytes(pcm[: len(pcm) - (len(pcm) % BYTES_PER_SAMPLE)])
    if sys.byteorder != "little":
        src.byteswap()
    if not src:
        return b""
    dst_count = max(1, int(round(len(src) * dst_rate / src_rate)))
    step = src_rate / dst_rate
    out = array.array("h", [0]) * dst_count
    last = len(src) - 1
    for index in range(dst_count):
        position = index * step
        left = int(position)
        if left >= last:
            out[index] = src[last]
            continue
        right = left + 1
        fraction = position - left
        value = src[left] * (1.0 - fraction) + src[right] * fraction
        out[index] = int(round(value))
    if sys.byteorder != "little":
        out.byteswap()
    return out.tobytes()


def decode_dub_audio(data: bytes, target_rate: int) -> bytes:
    """Decode WAV audio and convert it to mono 16-bit PCM at ``target_rate``."""
    rate, channels, pcm = decode_wav(data)
    mono = to_mono_pcm16(pcm, channels)
    return resample_pcm16(mono, rate, target_rate)


def build_ffmpeg_command(cfg: Config, offset_ms: int) -> List[str]:
    return [
        cfg.ffmpeg,
        "-hide_banner",
        "-loglevel",
        "error",
        "-nostdin",
        "-f",
        "s16le",
        "-ar",
        str(cfg.sample_rate),
        "-ac",
        "1",
        "-i",
        "pipe:0",
        "-c:a",
        "aac",
        "-b:a",
        cfg.aac_bitrate,
        "-output_ts_offset",
        f"{offset_ms / 1000.0:.3f}",
        "-f",
        "flv",
        companion_url(cfg),
    ]


def transcript_url(cfg: Config, since_ms: int) -> str:
    key = urllib.parse.quote(cfg.source_key, safe="/")
    return f"{cfg.api_base}/api/v1/transcripts/{key}?since_ms={max(0, int(since_ms))}&limit={cfg.query_limit}"


def poll_transcripts(cfg: Config, since_ms: int, timeout: float = 5.0) -> List[Dict[str, Any]]:
    """Fetch transcript segments whose end is after ``since_ms``."""
    headers = {"Accept": "application/json"}
    if cfg.api_token:
        headers["Authorization"] = f"Bearer {cfg.api_token}"
    request = urllib.request.Request(transcript_url(cfg, since_ms), headers=headers, method="GET")
    try:
        with urllib.request.urlopen(request, timeout=timeout) as response:
            payload = response.read(4 << 20)
    except urllib.error.HTTPError as exc:
        if exc.code == 404:
            return []
        raise PublisherError(f"transcript poll returned HTTP {exc.code}") from exc
    except (urllib.error.URLError, TimeoutError, OSError) as exc:
        raise PublisherError(f"transcript poll failed: {exc}") from exc
    try:
        decoded = json.loads(payload.decode("utf-8"))
    except (UnicodeDecodeError, ValueError) as exc:
        raise PublisherError("transcript poll returned invalid JSON") from exc
    segments = decoded.get("segments") if isinstance(decoded, dict) else None
    if not isinstance(segments, list):
        return []
    result: List[Dict[str, Any]] = []
    for segment in segments:
        if not isinstance(segment, dict):
            continue
        text = segment.get("text")
        start = segment.get("start_ms")
        end = segment.get("end_ms")
        if not isinstance(text, str) or not text.strip():
            continue
        if isinstance(start, bool) or not isinstance(start, int):
            continue
        if isinstance(end, bool) or not isinstance(end, int) or end <= start:
            continue
        result.append(segment)
    result.sort(key=lambda item: (item["start_ms"], item["end_ms"], str(item.get("id", ""))))
    return result


def request_dub(cfg: Config, segment: Dict[str, Any], timeout: float = 30.0) -> bytes:
    """Ask the dub backend for one segment's WAV clip."""
    payload: Dict[str, Any] = {
        "text": segment["text"],
        "language": cfg.language,
        "start_ms": segment["start_ms"],
        "end_ms": segment["end_ms"],
    }
    if cfg.voice:
        payload["voice"] = cfg.voice
    body = json.dumps(payload).encode("utf-8")
    request = urllib.request.Request(
        cfg.backend_url + "/dub",
        data=body,
        headers={"Content-Type": "application/json", "Accept": "audio/wav"},
        method="POST",
    )
    try:
        with urllib.request.urlopen(request, timeout=timeout) as response:
            return response.read(8 << 20)
    except urllib.error.HTTPError as exc:
        raise PublisherError(f"dub backend returned HTTP {exc.code}") from exc
    except (urllib.error.URLError, TimeoutError, OSError) as exc:
        raise PublisherError(f"dub request failed: {exc}") from exc


class Publisher:
    """Polls transcripts, dubs new segments, and publishes the companion stream.

    Every poll fetches the newest transcript segments (``since_ms=0``) and
    processes only keys that were not seen before, so a primary stream that
    restarts and rewinds its transcript timestamps near zero is picked up
    again. A new segment far behind the current companion timeline restarts
    the companion on the new timeline.
    """

    MAX_SEEN = 4096

    def __init__(
        self,
        cfg: Config,
        *,
        poll: Callable[[Config, int], List[Dict[str, Any]]] = poll_transcripts,
        dub: Callable[[Config, Dict[str, Any]], bytes] = request_dub,
        popen: Callable[..., subprocess.Popen] = subprocess.Popen,
        clock: Callable[[], float] = time.monotonic,
        sleep: Callable[[float], None] = time.sleep,
    ):
        self.cfg = cfg
        self._poll = poll
        self._dub = dub
        self._popen = popen
        self._clock = clock
        self._sleep = sleep
        self.scheduler: Optional[DubScheduler] = None
        self.process: Optional[subprocess.Popen] = None
        self.next_poll = 0.0
        self.next_chunk = 0.0
        self._seen: Dict[Tuple[Any, ...], None] = {}

    def _segment_key(self, segment: Dict[str, Any]) -> Tuple[Any, ...]:
        return (segment.get("id") or "", segment["start_ms"], segment["end_ms"], segment["text"])

    def _remember(self, key: Tuple[Any, ...]) -> None:
        self._seen[key] = None
        while len(self._seen) > self.MAX_SEEN:
            self._seen.pop(next(iter(self._seen)))

    def _start_process(self, offset_ms: int) -> None:
        command = build_ffmpeg_command(self.cfg, offset_ms)
        logging.info("publishing companion %s from %d ms", companion_stream_key(self.cfg), offset_ms)
        self.process = self._popen(
            command,
            stdin=subprocess.PIPE,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.PIPE,
        )

    def _stop_process(self) -> None:
        process, self.process = self.process, None
        if process is None:
            return
        try:
            if process.stdin is not None:
                process.stdin.close()
        except OSError:
            pass
        try:
            process.terminate()
            process.wait(timeout=5)
        except (OSError, subprocess.TimeoutExpired):
            try:
                process.kill()
            except OSError:
                pass
        stderr = getattr(process, "stderr", None)
        if stderr is not None:
            try:
                detail = stderr.read().decode("utf-8", "replace").strip()
            except (OSError, ValueError):
                detail = ""
            finally:
                try:
                    stderr.close()
                except OSError:
                    pass
            if detail:
                logging.warning("ffmpeg: %s", detail.splitlines()[-1])

    def _reset_timeline(self, first: Dict[str, Any]) -> None:
        self._stop_process()
        anchor = max(0, int(first["start_ms"])) + self.cfg.start_offset_ms
        self.scheduler = DubScheduler(anchor, self.cfg.sample_rate, self.cfg.chunk_ms)
        self._start_process(anchor)

    def _schedule_segment(self, segment: Dict[str, Any]) -> None:
        assert self.scheduler is not None
        key = self._segment_key(segment)
        self._remember(key)
        try:
            wav = self._dub(self.cfg, segment)
            pcm = decode_dub_audio(wav, self.cfg.sample_rate)
        except PublisherError as exc:
            logging.warning("skip segment %s: %s", key[0] or segment["start_ms"], exc)
            return
        self.scheduler.schedule(segment["start_ms"], pcm)

    def _handle_segments(self, segments: List[Dict[str, Any]]) -> None:
        if self.scheduler is not None:
            for segment in segments:
                if self._segment_key(segment) in self._seen:
                    continue
                if segment["start_ms"] + self.cfg.reset_tolerance_ms < self.scheduler.position_ms:
                    logging.info("transcript timeline reset at %d ms", segment["start_ms"])
                    boundary = segment["start_ms"]
                    # Old-timeline segments still in the poll window stay seen;
                    # keys near the new timeline are dropped so they can repeat.
                    self._seen = {
                        key: None
                        for key in self._seen
                        if key[1] > boundary + self.cfg.reset_tolerance_ms
                    }
                    self._reset_timeline(segment)
                    break
        for segment in segments:
            key = self._segment_key(segment)
            if key in self._seen:
                continue
            if self.scheduler is None:
                self._reset_timeline(segment)
            self._schedule_segment(segment)

    def _poll_once(self, now: float) -> None:
        try:
            segments = self._poll(self.cfg, 0)
        except PublisherError as exc:
            logging.warning("%s", exc)
            self.next_poll = now + self.cfg.poll_interval
            return
        self._handle_segments(segments)
        self.next_poll = now + self.cfg.poll_interval

    def _write(self, data: bytes) -> bool:
        try:
            assert self.process is not None and self.process.stdin is not None
            self.process.stdin.write(data)
            self.process.stdin.flush()
            return True
        except (BrokenPipeError, OSError, ValueError):
            logging.warning("ffmpeg pipe closed; restarting companion")
            self._stop_process()
            assert self.scheduler is not None
            self._start_process(self.scheduler.position_ms)
            return False

    def step(self, now: Optional[float] = None) -> None:
        """Advance the publisher by one loop iteration."""
        now = self._clock() if now is None else now
        if now >= self.next_poll:
            self._poll_once(now)
        if self.scheduler is None:
            return
        if self.process is not None and self.process.poll() is not None:
            logging.warning("ffmpeg exited with code %s; restarting companion", self.process.returncode)
            self._stop_process()
            self._start_process(self.scheduler.position_ms)
        chunk_seconds = self.cfg.chunk_ms / 1000.0
        if now >= self.next_chunk:
            behind = now - self.next_chunk
            chunks = min(50, int(behind / chunk_seconds) + 1)
            data = b"".join(self.scheduler.next_chunk() for _ in range(chunks))
            self.next_chunk += chunks * chunk_seconds
            if self.process is not None:
                self._write(data)

    def run(self, stop: Callable[[], bool]) -> None:
        chunk_seconds = self.cfg.chunk_ms / 1000.0
        while not stop():
            self.step()
            if self.scheduler is None:
                self._sleep(min(self.cfg.poll_interval, 0.2))
            else:
                self._sleep(chunk_seconds)
        self._stop_process()


def main() -> int:
    logging.basicConfig(
        level=logging.INFO,
        format="%(asctime)s %(levelname)s %(message)s",
    )
    try:
        config = Config.from_env()
    except ValueError as exc:
        logging.error("configuration error: %s", exc)
        return 2
    publisher = Publisher(config)
    stopping = {"flag": False}

    def _stop_on_signal(signum: int, frame: Any) -> None:
        stopping["flag"] = True

    try:
        signal.signal(signal.SIGTERM, _stop_on_signal)
        signal.signal(signal.SIGINT, _stop_on_signal)
    except (ValueError, OSError):
        pass
    logging.info(
        "dub publisher polling %s for %s -> %s (backend=%s token=%s)",
        config.api_base,
        config.source_key,
        companion_stream_key(config),
        config.backend_url,
        "set" if config.api_token else "unset",
    )
    publisher.run(lambda: stopping["flag"])
    return 0


if __name__ == "__main__":
    sys.exit(main())
