"""Self-tests for examples/mcp/multi_agent.py.

Run from the repository root:

    python3 -m unittest discover -s examples/mcp/tests -v

The tests use only the Python standard library. They start a fake LiveForge
MCP endpoint on localhost that advertises tools per bearer token and answers
tools/call and resources/read, then drive the coordinator/worker template
in-process and as a subprocess.
"""

from __future__ import annotations

import io
import json
import os
import pathlib
import subprocess
import sys
import tempfile
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

TESTS_DIR = pathlib.Path(__file__).resolve().parent
EXAMPLES_DIR = TESTS_DIR.parent
SCRIPT = EXAMPLES_DIR / "multi_agent.py"
sys.path.insert(0, str(EXAMPLES_DIR))

import mcp_client  # noqa: E402
import multi_agent  # noqa: E402

VIEWER = "viewer-token"
OPERATOR = "operator-token"
COORDINATOR = "coordinator-token"

VIEWER_TOOLS = ["liveforge_list_streams", "liveforge_get_stream", "liveforge_server_info"]
OPERATOR_TOOLS = VIEWER_TOOLS + [
    "liveforge_list_moderation_reviews",
    "liveforge_quota_status",
    "liveforge_review_moderation_hit",
]
PLANNER_TOOLS = VIEWER_TOOLS + ["liveforge_list_moderation_reviews", "liveforge_quota_status"]

STREAM = {
    "key": "live/demo",
    "state": "publishing",
    "video_codec": "h264",
    "audio_codec": "aac",
    "subscribers": {"hls": 2, "flv": 1},
}
STREAMS = {
    "total": 2,
    "streams": [STREAM, {"key": "live/idle", "state": "idle"}],
}
TRANSCRIPT = {"stream_key": "live/demo", "total": 1, "segments": [{"text": "hello"}]}
HITS = {
    "total": 2,
    "hits": [
        {"id": "hit_1", "stream_key": "live/demo", "status": "open"},
        {"id": "hit_2", "stream_key": "live/demo", "status": "open"},
    ],
}
QUOTA = {"enabled": True, "tenants": [{"name": "default"}], "totals": {"streams": 1}}


def tool_result(structured):
    return {"content": [{"type": "text", "text": json.dumps(structured)}], "structuredContent": structured}


def error_result(message):
    return {"content": [{"type": "text", "text": message}], "isError": True}


def lowercase_headers(request):
    return {name.lower(): value for name, value in request["headers"].items()}


class FakeLiveForgeMCP:
    """Fake stateless MCP endpoint that knows which tools each token may see."""

    def __init__(self, tokens, streams, tool_results=None):
        self.tokens = tokens
        self.streams = streams
        self.tool_results = tool_results or {}
        self.calls = []
        self.requests = []

    def respond(self, handler, request):
        self.requests.append(request)
        headers = lowercase_headers(request)
        authorization = headers.get("authorization", "")
        token = authorization[len("Bearer ") :] if authorization.startswith("Bearer ") else ""
        body = request["json"] or {}
        if token not in self.tokens:
            payload = b'{"error":"invalid_token"}'
            handler.send_response(401)
            handler.send_header("Content-Type", "application/json")
            handler.send_header("Content-Length", str(len(payload)))
            handler.send_header("WWW-Authenticate", 'Bearer error="invalid_token"')
            handler.end_headers()
            handler.wfile.write(payload)
            return
        method = body.get("method")
        if method == "tools/list":
            result = {
                "tools": [
                    {"name": name, "inputSchema": {"type": "object"}}
                    for name in sorted(self.tokens[token])
                ]
            }
        elif method == "resources/read":
            uri = body["params"]["uri"]
            if uri == "liveforge://streams":
                result = {
                    "contents": [
                        {"uri": uri, "mimeType": "application/json", "text": json.dumps(self.streams)}
                    ]
                }
            else:
                result = {"contents": []}
        elif method == "tools/call":
            name = body["params"]["name"]
            arguments = body["params"].get("arguments") or {}
            self.calls.append({"token": token, "tool": name, "arguments": arguments})
            result = self.call_result(token, name, arguments)
        else:
            result = {}
        frame = f"event: message\ndata: {json.dumps({'jsonrpc': '2.0', 'id': body.get('id'), 'result': result})}\n\n"
        payload = frame.encode("utf-8")
        handler.send_response(200)
        handler.send_header("Content-Type", "text/event-stream")
        handler.send_header("Content-Length", str(len(payload)))
        handler.end_headers()
        handler.wfile.write(payload)

    def call_result(self, token, name, arguments):
        if name not in self.tokens[token]:
            return error_result(f"unknown tool {name}")
        if name in self.tool_results:
            override = self.tool_results[name]
            if callable(override):
                return override(arguments, token)
            return override
        if name == "liveforge_list_streams":
            return tool_result(self.streams)
        return error_result(f"no fake result for {name}")


class FakeEndpoint:
    def __init__(self, responder):
        self.responder = responder
        outer = self

        class Handler(BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def do_POST(self):
                length = int(self.headers.get("Content-Length", "0") or "0")
                body = self.rfile.read(length)
                request = {"path": self.path, "headers": dict(self.headers.items()), "body": body}
                try:
                    request["json"] = json.loads(body) if body else None
                except ValueError:
                    request["json"] = None
                outer.responder(self, request)

            def log_message(self, format, *args):
                pass

        self.httpd = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.httpd.daemon_threads = True
        self.thread = threading.Thread(target=self.httpd.serve_forever, daemon=True)

    @property
    def url(self):
        host, port = self.httpd.server_address[:2]
        return f"http://{host}:{port}/mcp"

    def __enter__(self):
        self.thread.start()
        return self

    def __exit__(self, *exc):
        self.httpd.shutdown()
        self.httpd.server_close()
        self.thread.join(timeout=5)


def diagnose_task():
    return {
        "task_id": "diagnose:live/demo",
        "kind": "diagnose_stream",
        "stream_key": "live/demo",
        "required_tools": ["liveforge_get_stream"],
    }


def moderation_task():
    return {
        "task_id": "moderation:live/demo",
        "kind": "triage_moderation",
        "stream_key": "live/demo",
        "required_tools": ["liveforge_list_moderation_reviews"],
    }


def quota_task():
    return {
        "task_id": "quota",
        "kind": "check_quota",
        "stream_key": "",
        "required_tools": ["liveforge_quota_status"],
    }


def default_results():
    return {
        "liveforge_get_stream": tool_result(STREAM),
        "liveforge_get_transcript": tool_result(TRANSCRIPT),
        "liveforge_list_moderation_reviews": tool_result(HITS),
        "liveforge_quota_status": tool_result(QUOTA),
    }


class ToolNameTests(unittest.TestCase):
    def test_tool_names_ignores_malformed_entries(self):
        tools = [
            {"name": "liveforge_list_streams"},
            {"name": ""},
            {"description": "no name"},
            "not a dict",
            None,
        ]
        self.assertEqual(multi_agent.tool_names(tools), {"liveforge_list_streams"})

    def test_parse_worker_tokens(self):
        self.assertEqual(
            multi_agent.parse_worker_tokens(" viewer = token=with=equals , operator=two "),
            [("viewer", "token=with=equals"), ("operator", "two")],
        )
        for value in ("", "novalue", "=token", "name=", "a=1,a=2"):
            with self.subTest(value=value):
                with self.assertRaises(ValueError):
                    multi_agent.parse_worker_tokens(value)


class BuildPlanTests(unittest.TestCase):
    def test_plan_uses_list_streams_tool_when_advertised(self):
        fake = FakeLiveForgeMCP(
            {VIEWER: VIEWER_TOOLS + ["liveforge_list_moderation_reviews"]},
            STREAMS,
        )
        with FakeEndpoint(fake.respond) as endpoint:
            plan = multi_agent.build_plan(mcp_client.MCPClient(endpoint.url, VIEWER))
        self.assertEqual(
            plan["tasks"],
            [diagnose_task(), moderation_task()],
        )
        self.assertEqual(
            plan["tools"],
            sorted(VIEWER_TOOLS + ["liveforge_list_moderation_reviews"]),
        )
        self.assertEqual(
            fake.calls,
            [{"token": VIEWER, "tool": "liveforge_list_streams", "arguments": {"limit": 50}}],
        )
        self.assertFalse(any(request["json"]["method"] == "resources/read" for request in fake.requests))

    def test_plan_falls_back_to_streams_resource(self):
        fake = FakeLiveForgeMCP({VIEWER: ["liveforge_get_stream"]}, STREAMS)
        with FakeEndpoint(fake.respond) as endpoint:
            plan = multi_agent.build_plan(mcp_client.MCPClient(endpoint.url, VIEWER))
        self.assertEqual(plan["tasks"], [diagnose_task()])
        self.assertEqual(plan["tools"], ["liveforge_get_stream"])
        self.assertEqual(fake.calls, [])
        reads = [
            request["json"]["params"]["uri"]
            for request in fake.requests
            if request["json"]["method"] == "resources/read"
        ]
        self.assertEqual(reads, ["liveforge://streams"])

    def test_plan_includes_quota_task_when_advertised(self):
        fake = FakeLiveForgeMCP({OPERATOR: OPERATOR_TOOLS}, STREAMS)
        with FakeEndpoint(fake.respond) as endpoint:
            plan = multi_agent.build_plan(mcp_client.MCPClient(endpoint.url, OPERATOR))
        self.assertEqual(
            [task["task_id"] for task in plan["tasks"]],
            ["diagnose:live/demo", "moderation:live/demo", "quota"],
        )
        self.assertEqual(plan["tasks"][2], quota_task())

    def test_plan_skips_streams_without_key_or_not_publishing(self):
        streams = {
            "total": 4,
            "streams": [
                {"state": "publishing"},
                {"key": "", "state": "publishing"},
                {"key": "live/waiting", "state": "waiting_pull"},
                {"key": "live/demo", "state": "publishing"},
            ],
        }
        fake = FakeLiveForgeMCP({VIEWER: VIEWER_TOOLS}, streams)
        with FakeEndpoint(fake.respond) as endpoint:
            plan = multi_agent.build_plan(mcp_client.MCPClient(endpoint.url, VIEWER))
        self.assertEqual([task["stream_key"] for task in plan["tasks"]], ["live/demo"])

    def test_plan_rejects_payload_without_streams_list(self):
        fake = FakeLiveForgeMCP({VIEWER: VIEWER_TOOLS}, {"total": 0})
        with FakeEndpoint(fake.respond) as endpoint:
            with self.assertRaises(mcp_client.MCPError) as ctx:
                multi_agent.build_plan(mcp_client.MCPClient(endpoint.url, VIEWER))
        self.assertIn("streams list", str(ctx.exception))

    def test_plan_raises_when_list_streams_tool_errors(self):
        fake = FakeLiveForgeMCP(
            {VIEWER: VIEWER_TOOLS},
            STREAMS,
            tool_results={"liveforge_list_streams": error_result("stream hub unavailable")},
        )
        with FakeEndpoint(fake.respond) as endpoint:
            with self.assertRaises(mcp_client.MCPError) as ctx:
                multi_agent.build_plan(mcp_client.MCPClient(endpoint.url, VIEWER))
        self.assertIn("stream hub unavailable", str(ctx.exception))


class ExecuteTaskTests(unittest.TestCase):
    def test_diagnose_stream_ok_with_transcript(self):
        fake = FakeLiveForgeMCP(
            {VIEWER: VIEWER_TOOLS + ["liveforge_get_transcript"]},
            STREAMS,
            tool_results=default_results(),
        )
        with FakeEndpoint(fake.respond) as endpoint:
            client = mcp_client.MCPClient(endpoint.url, VIEWER)
            advertised = multi_agent.tool_names(client.list_tools())
            finding = multi_agent.execute_task(client, diagnose_task(), advertised)
        self.assertEqual(finding["status"], "ok")
        self.assertEqual(finding["summary"], "state=publishing; subscribers=3; video=h264; audio=aac")
        self.assertEqual(finding["details"], STREAM)
        self.assertEqual(finding["transcript"], {"status": "ok", "details": TRANSCRIPT})
        self.assertEqual(
            fake.calls,
            [
                {"token": VIEWER, "tool": "liveforge_get_stream", "arguments": {"key": "live/demo"}},
                {
                    "token": VIEWER,
                    "tool": "liveforge_get_transcript",
                    "arguments": {"stream_key": "live/demo", "limit": 20},
                },
            ],
        )

    def test_diagnose_stream_without_transcript_tool(self):
        fake = FakeLiveForgeMCP({VIEWER: VIEWER_TOOLS}, STREAMS, tool_results=default_results())
        with FakeEndpoint(fake.respond) as endpoint:
            client = mcp_client.MCPClient(endpoint.url, VIEWER)
            advertised = multi_agent.tool_names(client.list_tools())
            finding = multi_agent.execute_task(client, diagnose_task(), advertised)
        self.assertEqual(finding["status"], "ok")
        self.assertNotIn("transcript", finding)
        self.assertEqual([call["tool"] for call in fake.calls], ["liveforge_get_stream"])

    def test_diagnose_stream_tool_error_is_reported(self):
        fake = FakeLiveForgeMCP(
            {VIEWER: VIEWER_TOOLS},
            STREAMS,
            tool_results={"liveforge_get_stream": error_result('stream "live/demo" not found')},
        )
        with FakeEndpoint(fake.respond) as endpoint:
            client = mcp_client.MCPClient(endpoint.url, VIEWER)
            advertised = multi_agent.tool_names(client.list_tools())
            finding = multi_agent.execute_task(client, diagnose_task(), advertised)
        self.assertEqual(finding["status"], "error")
        self.assertEqual(finding["message"], 'stream "live/demo" not found')
        self.assertNotIn("details", finding)

    def test_structured_content_falls_back_to_text_json(self):
        text_only = {"content": [{"type": "text", "text": json.dumps(STREAM)}]}
        fake = FakeLiveForgeMCP(
            {VIEWER: VIEWER_TOOLS},
            STREAMS,
            tool_results={"liveforge_get_stream": text_only},
        )
        with FakeEndpoint(fake.respond) as endpoint:
            client = mcp_client.MCPClient(endpoint.url, VIEWER)
            advertised = multi_agent.tool_names(client.list_tools())
            finding = multi_agent.execute_task(client, diagnose_task(), advertised)
        self.assertEqual(finding["status"], "ok")
        self.assertEqual(finding["details"], STREAM)

    def test_skipped_when_token_lacks_required_tool(self):
        fake = FakeLiveForgeMCP({VIEWER: VIEWER_TOOLS}, STREAMS, tool_results=default_results())
        with FakeEndpoint(fake.respond) as endpoint:
            client = mcp_client.MCPClient(endpoint.url, VIEWER)
            advertised = multi_agent.tool_names(client.list_tools())
            finding = multi_agent.execute_task(client, moderation_task(), advertised)
        self.assertEqual(finding["status"], "skipped")
        self.assertIn("liveforge_list_moderation_reviews", finding["reason"])
        self.assertEqual(fake.calls, [])

    def test_unknown_kind_is_skipped(self):
        task = {"task_id": "mystery", "kind": "mystery", "stream_key": "", "required_tools": []}
        finding = multi_agent.execute_task(None, task, set())
        self.assertEqual(finding["status"], "skipped")
        self.assertIn("unknown task kind", finding["reason"])

    def test_needs_confirmation_is_reported_and_not_retried(self):
        confirmation = {
            "content": [{"type": "text", "text": "confirm"}],
            "inputRequests": {"confirm": {"method": "elicitation/create", "params": {}}},
            "requestState": "state-1",
        }
        fake = FakeLiveForgeMCP(
            {VIEWER: VIEWER_TOOLS},
            STREAMS,
            tool_results={"liveforge_get_stream": confirmation},
        )
        with FakeEndpoint(fake.respond) as endpoint:
            client = mcp_client.MCPClient(endpoint.url, VIEWER)
            advertised = multi_agent.tool_names(client.list_tools())
            finding = multi_agent.execute_task(client, diagnose_task(), advertised)
        self.assertEqual(finding["status"], "needs_confirmation")
        self.assertIn("does not confirm", finding["message"])
        self.assertEqual(len(fake.calls), 1)

    def test_triage_moderation_ok(self):
        fake = FakeLiveForgeMCP({OPERATOR: OPERATOR_TOOLS}, STREAMS, tool_results=default_results())
        with FakeEndpoint(fake.respond) as endpoint:
            client = mcp_client.MCPClient(endpoint.url, OPERATOR)
            advertised = multi_agent.tool_names(client.list_tools())
            finding = multi_agent.execute_task(client, moderation_task(), advertised)
        self.assertEqual(finding["status"], "ok")
        self.assertEqual(finding["summary"], "2 open moderation hit(s)")
        self.assertEqual(finding["details"], {"total": 2, "hit_ids": ["hit_1", "hit_2"]})
        self.assertEqual(
            fake.calls,
            [
                {
                    "token": OPERATOR,
                    "tool": "liveforge_list_moderation_reviews",
                    "arguments": {"status": "open", "stream_key": "live/demo", "limit": 50},
                }
            ],
        )

    def test_triage_moderation_tool_error(self):
        fake = FakeLiveForgeMCP(
            {OPERATOR: OPERATOR_TOOLS},
            STREAMS,
            tool_results={"liveforge_list_moderation_reviews": error_result("moderation module is not enabled")},
        )
        with FakeEndpoint(fake.respond) as endpoint:
            client = mcp_client.MCPClient(endpoint.url, OPERATOR)
            advertised = multi_agent.tool_names(client.list_tools())
            finding = multi_agent.execute_task(client, moderation_task(), advertised)
        self.assertEqual(finding["status"], "error")
        self.assertEqual(finding["message"], "moderation module is not enabled")

    def test_quota_ok(self):
        fake = FakeLiveForgeMCP({OPERATOR: OPERATOR_TOOLS}, STREAMS, tool_results=default_results())
        with FakeEndpoint(fake.respond) as endpoint:
            client = mcp_client.MCPClient(endpoint.url, OPERATOR)
            advertised = multi_agent.tool_names(client.list_tools())
            finding = multi_agent.execute_task(client, quota_task(), advertised)
        self.assertEqual(finding["status"], "ok")
        self.assertEqual(finding["summary"], "quota enabled; tenants=1")
        self.assertEqual(finding["details"], QUOTA)
        self.assertEqual(fake.calls, [{"token": OPERATOR, "tool": "liveforge_quota_status", "arguments": {}}])


class RunPlanTests(unittest.TestCase):
    def test_run_plan_dispatches_to_first_capable_worker(self):
        fake = FakeLiveForgeMCP(
            {VIEWER: VIEWER_TOOLS, OPERATOR: OPERATOR_TOOLS},
            STREAMS,
            tool_results=default_results(),
        )
        plan = {"tasks": [diagnose_task(), moderation_task(), quota_task()]}
        with FakeEndpoint(fake.respond) as endpoint:
            workers = [
                ("viewer", mcp_client.MCPClient(endpoint.url, VIEWER)),
                ("operator", mcp_client.MCPClient(endpoint.url, OPERATOR)),
            ]
            report = multi_agent.run_plan(workers, plan)
        self.assertEqual(
            [finding["worker"] for finding in report["findings"]],
            ["viewer", "operator", "operator"],
        )
        self.assertEqual(
            [finding["task_id"] for finding in report["findings"]],
            ["diagnose:live/demo", "moderation:live/demo", "quota"],
        )
        self.assertTrue(all(finding["status"] == "ok" for finding in report["findings"]))
        self.assertEqual(report["unassigned"], [])
        self.assertEqual(
            report["workers"],
            {"viewer": sorted(VIEWER_TOOLS), "operator": sorted(OPERATOR_TOOLS)},
        )

    def test_run_plan_reports_unassigned_tasks(self):
        fake = FakeLiveForgeMCP({VIEWER: VIEWER_TOOLS}, STREAMS, tool_results=default_results())
        plan = {"tasks": [moderation_task()]}
        with FakeEndpoint(fake.respond) as endpoint:
            workers = [("viewer", mcp_client.MCPClient(endpoint.url, VIEWER))]
            report = multi_agent.run_plan(workers, plan)
        self.assertEqual(report["findings"], [])
        self.assertEqual(
            report["unassigned"],
            [
                {
                    "task_id": "moderation:live/demo",
                    "required_tools": ["liveforge_list_moderation_reviews"],
                    "reason": "no worker token advertises the required tools",
                }
            ],
        )

    def test_run_plan_ignores_non_dict_tasks(self):
        fake = FakeLiveForgeMCP({VIEWER: VIEWER_TOOLS}, STREAMS, tool_results=default_results())
        with FakeEndpoint(fake.respond) as endpoint:
            workers = [("viewer", mcp_client.MCPClient(endpoint.url, VIEWER))]
            report = multi_agent.run_plan(workers, {"tasks": ["bad", None, diagnose_task()]})
        self.assertEqual([finding["task_id"] for finding in report["findings"]], ["diagnose:live/demo"])


class CliTests(unittest.TestCase):
    def test_plan_command_prints_json(self):
        fake = FakeLiveForgeMCP({VIEWER: VIEWER_TOOLS}, STREAMS)
        with FakeEndpoint(fake.respond) as endpoint:
            out, err = io.StringIO(), io.StringIO()
            rc = multi_agent.main(
                ["--url", endpoint.url, "plan"],
                stream=out,
                error=err,
                env={"LIVEFORGE_API_TOKEN": VIEWER},
            )
        self.assertEqual(rc, 0, err.getvalue())
        self.assertEqual(err.getvalue(), "")
        payload = json.loads(out.getvalue())
        self.assertEqual(payload["tasks"], [diagnose_task()])
        self.assertEqual(payload["tools"], sorted(VIEWER_TOOLS))
        self.assertEqual(
            lowercase_headers(fake.requests[0])["authorization"], f"Bearer {VIEWER}"
        )

    def test_plan_command_http_error_exits_1(self):
        fake = FakeLiveForgeMCP({VIEWER: VIEWER_TOOLS}, STREAMS)
        with FakeEndpoint(fake.respond) as endpoint:
            out, err = io.StringIO(), io.StringIO()
            rc = multi_agent.main(
                ["--url", endpoint.url, "plan"],
                stream=out,
                error=err,
                env={"LIVEFORGE_API_TOKEN": "wrong-token"},
            )
        self.assertEqual(rc, 1)
        self.assertEqual(out.getvalue(), "")
        self.assertIn("401", err.getvalue())

    def test_work_command_reads_plan_and_skips_unauthorized_tasks(self):
        fake = FakeLiveForgeMCP({VIEWER: VIEWER_TOOLS}, STREAMS, tool_results=default_results())
        with tempfile.TemporaryDirectory() as tmp:
            plan_path = pathlib.Path(tmp) / "plan.json"
            plan_path.write_text(json.dumps({"tasks": [diagnose_task(), moderation_task()]}))
            with FakeEndpoint(fake.respond) as endpoint:
                out, err = io.StringIO(), io.StringIO()
                rc = multi_agent.main(
                    ["--url", endpoint.url, "work", "--plan", str(plan_path), "--worker", "viewer"],
                    stream=out,
                    error=err,
                    env={"LIVEFORGE_API_TOKEN": VIEWER},
                )
        self.assertEqual(rc, 0, err.getvalue())
        payload = json.loads(out.getvalue())
        self.assertEqual(payload["worker"], "viewer")
        self.assertEqual(
            [(finding["task_id"], finding["status"]) for finding in payload["findings"]],
            [("diagnose:live/demo", "ok"), ("moderation:live/demo", "skipped")],
        )
        self.assertTrue(all(finding["worker"] == "viewer" for finding in payload["findings"]))

    def test_work_command_exits_1_on_error_finding(self):
        fake = FakeLiveForgeMCP(
            {VIEWER: VIEWER_TOOLS},
            STREAMS,
            tool_results={"liveforge_get_stream": error_result("stream not found")},
        )
        with tempfile.TemporaryDirectory() as tmp:
            plan_path = pathlib.Path(tmp) / "plan.json"
            plan_path.write_text(json.dumps({"tasks": [diagnose_task()]}))
            with FakeEndpoint(fake.respond) as endpoint:
                out, err = io.StringIO(), io.StringIO()
                rc = multi_agent.main(
                    ["--url", endpoint.url, "work", "--plan", str(plan_path)],
                    stream=out,
                    error=err,
                    env={"LIVEFORGE_API_TOKEN": VIEWER},
                )
        self.assertEqual(rc, 1)
        payload = json.loads(out.getvalue())
        self.assertEqual(payload["worker"], "worker")
        self.assertEqual(payload["findings"][0]["status"], "error")
        self.assertEqual(payload["findings"][0]["message"], "stream not found")

    def test_work_command_rejects_bad_plans(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = pathlib.Path(tmp)
            bad_json = tmp_path / "bad.json"
            bad_json.write_text("{not json")
            no_tasks = tmp_path / "no-tasks.json"
            no_tasks.write_text(json.dumps({"tools": []}))
            cases = [
                (str(tmp_path / "missing.json"), "cannot read plan"),
                (str(bad_json), "not valid JSON"),
                (str(no_tasks), "no tasks list"),
            ]
            for plan_path, message in cases:
                with self.subTest(plan=plan_path):
                    out, err = io.StringIO(), io.StringIO()
                    rc = multi_agent.main(
                        ["--url", "http://127.0.0.1:1/mcp", "work", "--plan", plan_path],
                        stream=out,
                        error=err,
                        env={"LIVEFORGE_API_TOKEN": VIEWER},
                    )
                    self.assertEqual(rc, 2)
                    self.assertEqual(out.getvalue(), "")
                    self.assertIn(message, err.getvalue())

    def test_demo_runs_coordinator_and_workers_with_separate_tokens(self):
        fake = FakeLiveForgeMCP(
            {COORDINATOR: PLANNER_TOOLS, VIEWER: VIEWER_TOOLS, OPERATOR: OPERATOR_TOOLS},
            STREAMS,
            tool_results=default_results(),
        )
        with FakeEndpoint(fake.respond) as endpoint:
            out, err = io.StringIO(), io.StringIO()
            rc = multi_agent.main(
                ["--url", endpoint.url, "demo"],
                stream=out,
                error=err,
                env={
                    "LIVEFORGE_COORDINATOR_TOKEN": COORDINATOR,
                    "LIVEFORGE_WORKER_TOKENS": f"viewer={VIEWER},operator={OPERATOR}",
                },
            )
        self.assertEqual(rc, 0, err.getvalue())
        report = json.loads(out.getvalue())
        self.assertEqual(
            [(finding["task_id"], finding["worker"]) for finding in report["findings"]],
            [
                ("diagnose:live/demo", "viewer"),
                ("moderation:live/demo", "operator"),
                ("quota", "operator"),
            ],
        )
        self.assertEqual(report["unassigned"], [])
        self.assertEqual(report["coordinator_tools"], sorted(PLANNER_TOOLS))
        used_tokens = {call["token"] for call in fake.calls}
        self.assertEqual(used_tokens, {COORDINATOR, VIEWER, OPERATOR})

    def test_demo_coordinator_falls_back_to_api_token(self):
        fake = FakeLiveForgeMCP({COORDINATOR: VIEWER_TOOLS, VIEWER: VIEWER_TOOLS}, STREAMS, tool_results=default_results())
        with FakeEndpoint(fake.respond) as endpoint:
            out, err = io.StringIO(), io.StringIO()
            rc = multi_agent.main(
                ["--url", endpoint.url, "demo"],
                stream=out,
                error=err,
                env={"LIVEFORGE_API_TOKEN": COORDINATOR, "LIVEFORGE_WORKER_TOKENS": f"viewer={VIEWER}"},
            )
        self.assertEqual(rc, 0, err.getvalue())
        report = json.loads(out.getvalue())
        self.assertEqual(report["coordinator_tools"], sorted(VIEWER_TOOLS))
        self.assertEqual([finding["worker"] for finding in report["findings"]], ["viewer"])

    def test_demo_rejects_invalid_worker_tokens_before_any_request(self):
        fake = FakeLiveForgeMCP({COORDINATOR: VIEWER_TOOLS}, STREAMS)
        cases = [
            ("", "no workers configured"),
            ("novalue", "NAME=TOKEN"),
            ("a=1,a=2", "duplicate worker name"),
        ]
        for value, message in cases:
            with self.subTest(value=value):
                with FakeEndpoint(fake.respond) as endpoint:
                    out, err = io.StringIO(), io.StringIO()
                    rc = multi_agent.main(
                        ["--url", endpoint.url, "demo"],
                        stream=out,
                        error=err,
                        env={"LIVEFORGE_COORDINATOR_TOKEN": COORDINATOR, "LIVEFORGE_WORKER_TOKENS": value},
                    )
                self.assertEqual(rc, 2)
                self.assertEqual(out.getvalue(), "")
                self.assertIn(message, err.getvalue())
        self.assertEqual(fake.requests, [])

    def test_demo_exits_1_when_a_task_is_unassigned(self):
        fake = FakeLiveForgeMCP(
            {COORDINATOR: PLANNER_TOOLS, VIEWER: VIEWER_TOOLS},
            STREAMS,
            tool_results=default_results(),
        )
        with FakeEndpoint(fake.respond) as endpoint:
            out, err = io.StringIO(), io.StringIO()
            rc = multi_agent.main(
                ["--url", endpoint.url, "demo"],
                stream=out,
                error=err,
                env={
                    "LIVEFORGE_COORDINATOR_TOKEN": COORDINATOR,
                    "LIVEFORGE_WORKER_TOKENS": f"viewer={VIEWER}",
                },
            )
        self.assertEqual(rc, 1)
        report = json.loads(out.getvalue())
        self.assertEqual(
            [entry["task_id"] for entry in report["unassigned"]],
            ["moderation:live/demo", "quota"],
        )
        self.assertEqual([finding["task_id"] for finding in report["findings"]], ["diagnose:live/demo"])

    def test_script_runs_as_a_standalone_process(self):
        fake = FakeLiveForgeMCP({VIEWER: VIEWER_TOOLS}, STREAMS)
        with FakeEndpoint(fake.respond) as endpoint:
            env = dict(os.environ)
            env["LIVEFORGE_MCP_URL"] = endpoint.url
            env["LIVEFORGE_API_TOKEN"] = VIEWER
            proc = subprocess.run(
                [sys.executable, str(SCRIPT), "plan"],
                capture_output=True,
                text=True,
                timeout=30,
                env=env,
            )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(proc.stderr, "")
        payload = json.loads(proc.stdout)
        self.assertEqual(payload["tasks"], [diagnose_task()])
        self.assertEqual(lowercase_headers(fake.requests[0])["authorization"], f"Bearer {VIEWER}")


if __name__ == "__main__":
    unittest.main()
