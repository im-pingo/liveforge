#!/usr/bin/env python3
"""Coordinator and specialist workers over the LiveForge MCP control plane.

LiveForge's MCP endpoint is stateless (protocol 2026-07-28): every POST is
independent and the advertised tools are built from the bearer token's role.
That makes a simple multi-agent pattern work without shared sessions:

1. The **coordinator** holds a read-only token. It lists the tools its token
   advertises, reads the publishing streams (``liveforge_list_streams`` or the
   ``liveforge://streams`` resource), and writes a JSON work plan of read-only
   tasks: diagnose each publishing stream, triage its open moderation hits when
   the moderation module is loaded, and check tenant quota when the quota
   module is loaded.
2. Each **worker** holds its own token and therefore its own role, audit
   identity, and tool list. A worker only executes tasks whose required tools
   its token advertises; everything else is reported as ``skipped`` so the
   split of duties stays visible.
3. Workers never confirm destructive actions. If a tool answers with an
   input-required result (the multi-round-trip confirmation used by
   ``liveforge_kick_publisher``, ``liveforge_dial_voice_call``, and
   ``liveforge_hangup_voice_call``), the finding is ``needs_confirmation`` and
   the template stops there for a human or an operator agent to handle.

Commands:

    multi_agent.py plan                     # coordinator writes a plan to stdout
    multi_agent.py work --plan plan.json    # one worker runs what it can
    multi_agent.py demo                     # coordinator + workers in one pass

Environment:
    LIVEFORGE_MCP_URL             MCP endpoint (default: http://127.0.0.1:8090/mcp)
    LIVEFORGE_API_TOKEN           token for ``plan`` and ``work``
    LIVEFORGE_COORDINATOR_TOKEN   coordinator token for ``demo`` (falls back to
                                  LIVEFORGE_API_TOKEN)
    LIVEFORGE_WORKER_TOKENS       comma-separated ``name=token`` pairs for
                                  ``demo``, for example ``viewer=viewer-token,operator=operator-token``
    LIVEFORGE_WORKER_NAME         worker name recorded by ``work`` (default: worker)

Exit codes: 0 when every executed task is ``ok`` or ``skipped`` and no task is
unassigned, 1 on a request error or a finding in another state, 2 on invalid
usage or an invalid plan, 130 when interrupted.

Only the Python standard library is used. Bring your own model loop: this
script is the MCP plumbing each agent calls.
"""

from __future__ import annotations

import argparse
import json
import os
import pathlib
import sys

import mcp_client

PROG = "multi_agent"
DEFAULT_URL = "http://127.0.0.1:8090/mcp"
ENV_URL = "LIVEFORGE_MCP_URL"
ENV_TOKEN = "LIVEFORGE_API_TOKEN"
ENV_COORDINATOR_TOKEN = "LIVEFORGE_COORDINATOR_TOKEN"
ENV_WORKER_TOKENS = "LIVEFORGE_WORKER_TOKENS"
ENV_WORKER_NAME = "LIVEFORGE_WORKER_NAME"

STREAMS_RESOURCE = "liveforge://streams"
TOOL_LIST_STREAMS = "liveforge_list_streams"
TOOL_GET_STREAM = "liveforge_get_stream"
TOOL_GET_TRANSCRIPT = "liveforge_get_transcript"
TOOL_LIST_MODERATION = "liveforge_list_moderation_reviews"
TOOL_QUOTA_STATUS = "liveforge_quota_status"

KIND_DIAGNOSE = "diagnose_stream"
KIND_MODERATION = "triage_moderation"
KIND_QUOTA = "check_quota"

STATUS_OK = "ok"
STATUS_ERROR = "error"
STATUS_SKIPPED = "skipped"
STATUS_NEEDS_CONFIRMATION = "needs_confirmation"

STREAM_LIST_LIMIT = 50
TRANSCRIPT_LIMIT = 20
MODERATION_LIMIT = 50


def tool_names(tools):
    """Return the set of tool names from a ``tools/list`` result."""
    names = set()
    if isinstance(tools, list):
        for tool in tools:
            if isinstance(tool, dict) and isinstance(tool.get("name"), str) and tool["name"]:
                names.add(tool["name"])
    return names


def parse_worker_tokens(value):
    """Parse ``name=token,name=token`` into ``[(name, token), ...]``."""
    workers = []
    seen = set()
    for item in (value or "").split(","):
        item = item.strip()
        if not item:
            continue
        name, sep, token = item.partition("=")
        name = name.strip()
        token = token.strip()
        if not sep or not name or not token:
            raise ValueError(f"worker token entry {item!r} must be NAME=TOKEN")
        if name in seen:
            raise ValueError(f"duplicate worker name {name!r}")
        seen.add(name)
        workers.append((name, token))
    if not workers:
        raise ValueError("no workers configured")
    return workers


def structured_payload(result):
    """Return the structured tool output, falling back to JSON text content."""
    if isinstance(result.structured, dict):
        return result.structured
    text = result.text
    if text:
        try:
            parsed = json.loads(text)
        except ValueError:
            return {}
        if isinstance(parsed, dict):
            return parsed
    return {}


def interpret_result(result, tool):
    """Map a tool result to ``(status, message, details)``."""
    if result.needs_confirmation:
        return (
            STATUS_NEEDS_CONFIRMATION,
            f"{tool} returned an input-required confirmation request; "
            "this template does not confirm automatically",
            None,
        )
    if result.is_error:
        return STATUS_ERROR, result.text or f"{tool} failed", None
    return STATUS_OK, "", structured_payload(result)


def fetch_streams(client, tools):
    """Read the stream list with the tool when advertised, else the resource."""
    if TOOL_LIST_STREAMS in tools:
        result = client.call_tool(TOOL_LIST_STREAMS, {"limit": STREAM_LIST_LIMIT})
        status, message, payload = interpret_result(result, TOOL_LIST_STREAMS)
        if status != STATUS_OK:
            raise mcp_client.MCPError(f"{TOOL_LIST_STREAMS} failed: {message}")
    else:
        payload = client.read_json_resource(STREAMS_RESOURCE)
    streams = payload.get("streams") if isinstance(payload, dict) else None
    if not isinstance(streams, list):
        raise mcp_client.MCPError("streams payload has no streams list")
    return [stream for stream in streams if isinstance(stream, dict)]


def _task(task_id, kind, stream_key, required_tools):
    return {
        "task_id": task_id,
        "kind": kind,
        "stream_key": stream_key,
        "required_tools": list(required_tools),
    }


def build_plan(coordinator):
    """Build the read-only work plan from the coordinator's tools and streams."""
    tools = tool_names(coordinator.list_tools())
    tasks = []
    for stream in fetch_streams(coordinator, tools):
        key = stream.get("key")
        if not isinstance(key, str) or not key:
            continue
        if stream.get("state") != "publishing":
            continue
        tasks.append(_task(f"diagnose:{key}", KIND_DIAGNOSE, key, [TOOL_GET_STREAM]))
        if TOOL_LIST_MODERATION in tools:
            tasks.append(_task(f"moderation:{key}", KIND_MODERATION, key, [TOOL_LIST_MODERATION]))
    if TOOL_QUOTA_STATUS in tools:
        tasks.append(_task("quota", KIND_QUOTA, "", [TOOL_QUOTA_STATUS]))
    return {"tasks": tasks, "tools": sorted(tools)}


def execute_task(client, task, advertised):
    """Run one task with one worker client and return a finding dict."""
    kind = task.get("kind")
    stream_key = task.get("stream_key") if isinstance(task.get("stream_key"), str) else ""
    finding = {
        "task_id": task.get("task_id", ""),
        "kind": kind,
        "stream_key": stream_key,
    }
    required = task.get("required_tools")
    required = required if isinstance(required, list) else []
    missing = [name for name in required if not isinstance(name, str) or name not in advertised]
    if missing:
        finding.update(
            status=STATUS_SKIPPED,
            reason="token does not advertise " + ", ".join(str(name) for name in missing),
        )
        return finding
    if kind == KIND_DIAGNOSE:
        return _diagnose_stream(client, finding, stream_key, advertised)
    if kind == KIND_MODERATION:
        return _triage_moderation(client, finding, stream_key)
    if kind == KIND_QUOTA:
        return _check_quota(client, finding)
    finding.update(status=STATUS_SKIPPED, reason=f"unknown task kind {kind!r}")
    return finding


def _diagnose_stream(client, finding, stream_key, advertised):
    result = client.call_tool(TOOL_GET_STREAM, {"key": stream_key})
    status, message, stream = interpret_result(result, TOOL_GET_STREAM)
    if status != STATUS_OK:
        finding.update(status=status, message=message)
        return finding
    subscribers = stream.get("subscribers")
    subscriber_count = 0
    if isinstance(subscribers, dict):
        subscriber_count = sum(
            value for value in subscribers.values() if isinstance(value, int) and not isinstance(value, bool)
        )
    finding["summary"] = (
        f"state={stream.get('state', 'unknown')}; subscribers={subscriber_count}; "
        f"video={stream.get('video_codec') or 'none'}; audio={stream.get('audio_codec') or 'none'}"
    )
    finding["details"] = stream
    if TOOL_GET_TRANSCRIPT in advertised:
        transcript = client.call_tool(
            TOOL_GET_TRANSCRIPT, {"stream_key": stream_key, "limit": TRANSCRIPT_LIMIT}
        )
        transcript_status, transcript_message, transcript_details = interpret_result(
            transcript, TOOL_GET_TRANSCRIPT
        )
        if transcript_status == STATUS_OK:
            finding["transcript"] = {"status": STATUS_OK, "details": transcript_details}
        else:
            finding["transcript"] = {"status": transcript_status, "message": transcript_message}
    finding["status"] = STATUS_OK
    return finding


def _triage_moderation(client, finding, stream_key):
    result = client.call_tool(
        TOOL_LIST_MODERATION,
        {"status": "open", "stream_key": stream_key, "limit": MODERATION_LIMIT},
    )
    status, message, details = interpret_result(result, TOOL_LIST_MODERATION)
    if status != STATUS_OK:
        finding.update(status=status, message=message)
        return finding
    hits = details.get("hits") if isinstance(details.get("hits"), list) else []
    total = details.get("total")
    if not isinstance(total, int) or isinstance(total, bool):
        total = len(hits)
    hit_ids = [hit.get("id") for hit in hits if isinstance(hit, dict) and isinstance(hit.get("id"), str)]
    finding.update(
        status=STATUS_OK,
        summary=f"{total} open moderation hit(s)",
        details={"total": total, "hit_ids": hit_ids},
    )
    return finding


def _check_quota(client, finding):
    result = client.call_tool(TOOL_QUOTA_STATUS, {})
    status, message, details = interpret_result(result, TOOL_QUOTA_STATUS)
    if status != STATUS_OK:
        finding.update(status=status, message=message)
        return finding
    tenants = details.get("tenants") if isinstance(details.get("tenants"), list) else []
    enabled = "enabled" if details.get("enabled") else "disabled"
    finding.update(
        status=STATUS_OK,
        summary=f"quota {enabled}; tenants={len(tenants)}",
        details=details,
    )
    return finding


def run_plan(workers, plan):
    """Dispatch each task to the first worker whose token advertises its tools."""
    advertised = {}
    for name, client in workers:
        advertised[name] = tool_names(client.list_tools())
    findings = []
    unassigned = []
    tasks = plan.get("tasks") if isinstance(plan, dict) else None
    for task in tasks if isinstance(tasks, list) else []:
        if not isinstance(task, dict):
            continue
        required = task.get("required_tools")
        required = [name for name in required if isinstance(name, str)] if isinstance(required, list) else []
        chosen = None
        for name, client in workers:
            if all(tool in advertised[name] for tool in required):
                chosen = (name, client)
                break
        if chosen is None:
            unassigned.append(
                {
                    "task_id": task.get("task_id", ""),
                    "required_tools": list(required),
                    "reason": "no worker token advertises the required tools",
                }
            )
            continue
        name, client = chosen
        finding = execute_task(client, task, advertised[name])
        finding["worker"] = name
        findings.append(finding)
    return {
        "workers": {name: sorted(advertised[name]) for name, _ in workers},
        "findings": findings,
        "unassigned": unassigned,
    }


def _emit(stream, payload):
    print(json.dumps(payload, indent=2, sort_keys=True), file=stream, flush=True)


def _exit_code(findings, unassigned=()):
    if unassigned:
        return 1
    for finding in findings:
        if finding.get("status") not in (STATUS_OK, STATUS_SKIPPED):
            return 1
    return 0


def _run_work(args, url, env, stream, error):
    try:
        if args.plan == "-":
            raw = sys.stdin.read()
        else:
            raw = pathlib.Path(args.plan).read_text(encoding="utf-8")
    except OSError as exc:
        print(f"{PROG}: cannot read plan {args.plan}: {exc}", file=error, flush=True)
        return 2
    try:
        plan = json.loads(raw)
    except ValueError as exc:
        print(f"{PROG}: plan is not valid JSON: {exc}", file=error, flush=True)
        return 2
    tasks = plan.get("tasks") if isinstance(plan, dict) else None
    if not isinstance(tasks, list):
        print(f"{PROG}: plan has no tasks list", file=error, flush=True)
        return 2
    worker = args.worker or env.get(ENV_WORKER_NAME) or "worker"
    client = mcp_client.MCPClient(url, env.get(ENV_TOKEN) or None)
    advertised = tool_names(client.list_tools())
    findings = []
    for task in tasks:
        if not isinstance(task, dict):
            continue
        finding = execute_task(client, task, advertised)
        finding["worker"] = worker
        findings.append(finding)
    _emit(stream, {"worker": worker, "findings": findings})
    return _exit_code(findings)


def _run_demo(url, env, stream, error):
    raw_workers = env.get(ENV_WORKER_TOKENS, "")
    try:
        worker_tokens = parse_worker_tokens(raw_workers)
    except ValueError as exc:
        print(f"{PROG}: {ENV_WORKER_TOKENS}: {exc}", file=error, flush=True)
        return 2
    coordinator_token = env.get(ENV_COORDINATOR_TOKEN) or env.get(ENV_TOKEN) or None
    coordinator = mcp_client.MCPClient(url, coordinator_token)
    plan = build_plan(coordinator)
    workers = [(name, mcp_client.MCPClient(url, token)) for name, token in worker_tokens]
    report = run_plan(workers, plan)
    report["coordinator_tools"] = plan["tools"]
    _emit(stream, report)
    return _exit_code(report["findings"], report["unassigned"])


def build_parser():
    parser = argparse.ArgumentParser(
        prog=PROG,
        description=(
            "Coordinator and specialist workers over the LiveForge MCP control plane "
            "(stateless Streamable HTTP, protocol 2026-07-28)."
        ),
    )
    parser.add_argument(
        "--url",
        default=None,
        help=f"MCP endpoint URL (default: ${ENV_URL} or {DEFAULT_URL})",
    )
    sub = parser.add_subparsers(dest="command", required=True)
    sub.add_parser("plan", help="coordinator lists tools and streams and prints a JSON work plan")
    work = sub.add_parser("work", help="one worker executes the tasks its token can perform")
    work.add_argument(
        "--plan",
        required=True,
        metavar="PATH",
        help="plan file written by the plan command, or - to read stdin",
    )
    work.add_argument("--worker", default=None, help=f"worker name recorded in findings (default: ${ENV_WORKER_NAME} or worker)")
    sub.add_parser("demo", help="run coordinator and workers in one pass")
    return parser


def main(argv=None, stream=None, error=None, env=None):
    stream = sys.stdout if stream is None else stream
    error = sys.stderr if error is None else error
    env = os.environ if env is None else env
    args = build_parser().parse_args(argv)
    url = args.url or env.get(ENV_URL) or DEFAULT_URL
    try:
        if args.command == "plan":
            client = mcp_client.MCPClient(url, env.get(ENV_TOKEN) or None)
            _emit(stream, build_plan(client))
            return 0
        if args.command == "work":
            return _run_work(args, url, env, stream, error)
        if args.command == "demo":
            return _run_demo(url, env, stream, error)
    except mcp_client.MCPError as exc:
        print(f"{PROG}: {exc}", file=error, flush=True)
        return 1
    except KeyboardInterrupt:
        print(f"{PROG}: interrupted", file=error, flush=True)
        return 130
    return 2


if __name__ == "__main__":
    sys.exit(main())
