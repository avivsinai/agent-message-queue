#!/usr/bin/env python3
"""Exercise the owner notifier through a fake watch and local HTTP services."""

from __future__ import annotations

import json
import os
import pathlib
import shutil
import stat
import subprocess
import tempfile
import threading
import unittest
from http.server import BaseHTTPRequestHandler, HTTPServer


ROOT = pathlib.Path(__file__).resolve().parents[1]
SCRIPT = ROOT / "examples" / "owner-notify.sh"
BOARD = "https://board.example.invalid/open/"
FOLLOW_ID = "2027-01-02T12-00-00.000Z_pid1_follow"
RESULT_SUBJECT = "Private result"
REQUEST_SUBJECT = "Private request"


class Service:
    def __init__(self, name: str):
        self.name = name
        self.requests: list[dict[str, object]] = []
        self.fail_requests = {2}
        self.redirect_first = False
        service = self

        class Handler(BaseHTTPRequestHandler):
            def do_POST(self) -> None:  # noqa: N802 - stdlib handler API
                length = int(self.headers.get("Content-Length", "0"))
                body = self.rfile.read(length)
                service.requests.append({
                    "path": self.path,
                    "authorization": self.headers.get("Authorization", ""),
                    "body": body,
                })
                if service.redirect_first and len(service.requests) == 1:
                    self.send_response(302)
                    self.send_header("Location", "/accepted")
                    self.end_headers()
                    return
                # The first result send fails. The next watch line must retry it.
                if len(service.requests) in service.fail_requests:
                    self.send_response(500)
                    self.end_headers()
                    return
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.end_headers()
                self.wfile.write(b'{"ok":true}')

            def log_message(self, *_args: object) -> None:
                pass

        self.server = HTTPServer(("127.0.0.1", 0), Handler)
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.thread.start()

    @property
    def url(self) -> str:
        host, port = self.server.server_address
        return f"http://{host}:{port}"

    def close(self) -> None:
        self.server.shutdown()
        self.server.server_close()
        self.thread.join(timeout=2)


class OwnerNotifyTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls) -> None:
        missing = [tool for tool in ("sh", "jq", "curl") if shutil.which(tool) is None]
        if missing:
            raise unittest.SkipTest("owner notifier requires: " + ", ".join(missing))

    def setUp(self) -> None:
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.dir = pathlib.Path(self.temp.name)
        self.state = self.dir / "state"
        self.bin = self.dir / "bin"
        self.bin.mkdir()
        self.lines = self.dir / "watch-lines"
        fake_amq = self.bin / "amq"
        fake_amq.write_text('#!/bin/sh\ncat "$AMQ_FAKE_WATCH_LINES"\n', encoding="utf-8")
        fake_amq.chmod(0o755)
        service_name = self._testMethodName.removeprefix("test_")
        self.service = Service(service_name if service_name in {"telegram", "slack", "ntfy"} else "ntfy")
        self.addCleanup(self.service.close)
        self.secret = self.dir / "service.conf"

    def run_notifier(self, lines: list[dict[str, object]], *, subjects: bool = False) -> subprocess.CompletedProcess[str]:
        self.lines.write_text("".join(json.dumps(line) + "\n" for line in lines), encoding="utf-8")
        env = os.environ.copy()
        env.update({
            "PATH": str(self.bin) + os.pathsep + env["PATH"],
            "AMQ_FAKE_WATCH_LINES": str(self.lines),
            "AMQ_NOTIFY_STATE_DIR": str(self.state),
            "AMQ_NOTIFY_SECRET_FILE": str(self.secret),
            "AMQ_BOARD_URL": BOARD,
            "AMQ_NOTIFY_SUBJECTS": "1" if subjects else "0",
        })
        if self.service.name == "telegram":
            env["AMQ_TELEGRAM_CHAT_ID"] = "12345"
        if self.service.name == "slack":
            env["AMQ_SLACK_CHANNEL"] = "C12345"
        return subprocess.run(
            ["sh", str(SCRIPT), self.service.name],
            env=env,
            text=True,
            capture_output=True,
            timeout=15,
            check=False,
        )

    def secret_config(self) -> str:
        if self.service.name == "telegram":
            return f'url = "{self.service.url}/botTEST_TOKEN/sendMessage"\n'
        if self.service.name == "slack":
            return f'url = "{self.service.url}/api/chat.postMessage"\nheader = "Authorization: Bearer TEST_TOKEN"\n'
        return f'url = "{self.service.url}/owner-topic"\nheader = "Authorization: Bearer TEST_TOKEN"\n'

    def texts(self, requests: list[dict[str, object]]) -> list[str]:
        if self.service.name == "ntfy":
            return [request["body"].decode() for request in requests]
        return [json.loads(request["body"])["text"] for request in requests]

    def exercise_service(self) -> None:
        self.secret.write_text(self.secret_config(), encoding="utf-8")
        self.secret.chmod(0o600)
        snapshot = {"event": "snapshot", "open": 1, "follows": []}
        new_result = {
            "event": "followed",
            "open": 1,
            "follows": [{
                "record": {"id": FOLLOW_ID},
                "state": "result",
                "result": {"subject": RESULT_SUBJECT},
            }],
        }
        heartbeat = {"event": "heartbeat", "open": 1, "follows": new_result["follows"]}
        # The subject opt-in is covered on Slack; Telegram and ntfy prove the
        # default carries no request or result subject.
        subjects = self.service.name == "slack"
        first = self.run_notifier([
            {**snapshot, "requests": [{"subject": REQUEST_SUBJECT}]},
            new_result,
            heartbeat,
        ], subjects=subjects)
        self.assertEqual(first.returncode, 1, first.stderr)
        self.assertIn("watch stopped", first.stderr)
        self.assertEqual(len(self.service.requests), 4, self.service.requests)

        expected_paths = {
            "telegram": "/botTEST_TOKEN/sendMessage",
            "slack": "/api/chat.postMessage",
            "ntfy": "/owner-topic",
        }
        for request in self.service.requests:
            self.assertEqual(request["path"], expected_paths[self.service.name])
            if self.service.name != "telegram":
                self.assertEqual(request["authorization"], "Bearer TEST_TOKEN")
        if self.service.name == "telegram":
            self.assertEqual(json.loads(self.service.requests[0]["body"])["chat_id"], "12345")
        if self.service.name == "slack":
            self.assertEqual(json.loads(self.service.requests[0]["body"])["channel"], "C12345")

        texts = self.texts(self.service.requests)
        expected_result = "AMQ: a result you asked for is ready."
        expected_count = "AMQ: 1 request waiting."
        if subjects:
            expected_result += f"\nSubject: {RESULT_SUBJECT}"
            expected_count += f"\nSubject: {REQUEST_SUBJECT}"
        expected_result += f" {BOARD}"
        expected_count += f" {BOARD}"
        self.assertEqual(texts, [
            expected_count,
            expected_result,  # HTTP 500: not recorded as sent.
            expected_result,  # The heartbeat retries the same result.
            "AMQ notices stopped. Restart the notifier. " + BOARD,
        ])
        if not subjects:
            self.assertNotIn(RESULT_SUBJECT, "".join(texts))
            self.assertNotIn(REQUEST_SUBJECT, "".join(texts))

        sent = self.state / "sent-results"
        count = self.state / "last-open"
        self.assertEqual(sent.read_text(encoding="utf-8"), FOLLOW_ID + "\n")
        self.assertEqual(count.read_text(encoding="utf-8"), "1\n")
        self.assertEqual(stat.S_IMODE(sent.stat().st_mode), 0o600)
        self.assertEqual(stat.S_IMODE(count.stat().st_mode), 0o600)

        # A restart sees the same result and open count. Only the required
        # stopped notice is new; neither durable notice is sent twice.
        second = self.run_notifier([{**new_result, "event": "snapshot"}], subjects=subjects)
        self.assertEqual(second.returncode, 1, second.stderr)
        self.assertEqual(len(self.service.requests), 5, self.service.requests)
        self.assertEqual(self.texts(self.service.requests[-1:]), [
            "AMQ notices stopped. Restart the notifier. " + BOARD,
        ])
        self.assertEqual(sent.read_text(encoding="utf-8"), FOLLOW_ID + "\n")
        self.assertEqual(count.read_text(encoding="utf-8"), "1\n")

    def test_partial_snapshot_preserves_dedup_and_false_event(self) -> None:
        self.secret.write_text(f'url = "{self.service.url}/owner-topic"\n', encoding="utf-8")
        self.secret.chmod(0o600)
        self.service.fail_requests = set()
        self.state.mkdir(mode=0o700)
        (self.state / "sent-results").touch(mode=0o600)
        count = self.state / "last-open"
        count.write_text("1\n", encoding="utf-8")
        count.chmod(0o600)

        result = self.run_notifier([
            {"event": "snapshot", "open": 0, "coverage": {"complete": False}, "requests": [], "follows": []},
            {"event": "heartbeat", "open": 1, "complete": True, "follows": []},
            {"event": "opened", "open": 2, "complete": False, "request": {"subject": REQUEST_SUBJECT}, "follows": []},
        ])
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertEqual(self.texts(self.service.requests), [
            "AMQ: at least 2 requests waiting (the list is incomplete). " + BOARD,
            "AMQ notices stopped. Restart the notifier. " + BOARD,
        ])
        self.assertEqual(count.read_text(encoding="utf-8"), "2\n")

    def test_count_on_a_list_that_is_never_complete(self) -> None:
        # Review of #3423: one old ambiguous reply keeps every line partial. The
        # saved count never fell, so a new request sent no notice. An unread
        # file at a restart must still not repeat a notice.
        self.secret.write_text(f'url = "{self.service.url}/owner-topic"\n', encoding="utf-8")
        self.secret.chmod(0o600)
        self.service.fail_requests = set()
        ambiguous = {"complete": False, "skipped": [], "unresolved_lineage": []}
        unread = {**ambiguous, "skipped": [{"path": "q.md", "error": "permission denied"}]}
        for lines, want in [
            ([{"event": "snapshot", "open": 2, "coverage": ambiguous},
              {"event": "closed", "open": 1, "complete": False},
              {"event": "opened", "open": 2, "complete": False}], 2),
            # One more was answered while the notifier was stopped.
            ([{"event": "snapshot", "open": 1, "coverage": ambiguous},
              {"event": "opened", "open": 2, "complete": False}], 1),
            ([{"event": "snapshot", "open": 1, "coverage": unread},
              {"event": "heartbeat", "open": 1, "complete": False},
              {"event": "opened", "open": 2, "complete": True}], 0),
        ]:
            with self.subTest(lines=lines):
                self.service.requests.clear()
                result = self.run_notifier(lines)
                self.assertEqual(self.texts(self.service.requests), [
                    "AMQ: at least 2 requests waiting (the list is incomplete). " + BOARD,
                ] * want + ["AMQ notices stopped. Restart the notifier. " + BOARD], result.stderr)

    def test_ntfy_redirect_retries_without_advancing_state(self) -> None:
        self.secret.write_text(f'url = "{self.service.url}/owner-topic"\n', encoding="utf-8")
        self.secret.chmod(0o600)
        self.service.fail_requests = set()
        self.service.redirect_first = True
        result_line = {
            "event": "followed",
            "open": 0,
            "follows": [{
                "record": {"id": FOLLOW_ID},
                "state": "result",
                "result": {"subject": RESULT_SUBJECT},
            }],
        }
        result = self.run_notifier([result_line, {**result_line, "event": "heartbeat"}])
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertEqual(self.texts(self.service.requests), [
            "AMQ: a result you asked for is ready. " + BOARD,
            "AMQ: a result you asked for is ready. " + BOARD,
            "AMQ notices stopped. Restart the notifier. " + BOARD,
        ])
        self.assertEqual((self.state / "sent-results").read_text(encoding="utf-8"), FOLLOW_ID + "\n")

    def test_telegram(self) -> None:
        self.exercise_service()

    def test_slack(self) -> None:
        self.exercise_service()

    def test_ntfy(self) -> None:
        self.exercise_service()


if __name__ == "__main__":
    unittest.main()
