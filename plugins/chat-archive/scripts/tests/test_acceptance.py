"""Behavioral checks for the disposable native acceptance driver."""
import argparse
import json
from pathlib import Path
import sys
from types import SimpleNamespace
import unittest
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "native"))
import acceptance as A
import fuse
import harness as H
import store_smoke


class AcceptanceTests(unittest.TestCase):
    def test_only_known_phases_before_setup(self):
        self.assertEqual(A.select_phases("fixture"), {"fixture"})
        self.assertEqual(A.select_phases(A.PHASES), {"main", "duplex", "failover", "fixture",
                                                      "memory", "latency", "blackhole"})
        for selection in ("", "fixtur", "main,fixtur", "main,", ",fixture"):
            with self.subTest(selection=selection), self.assertRaises(argparse.ArgumentTypeError):
                A.select_phases(selection)

    def test_fresh_capture_requires_an_ok_for_each_part_of_one_request(self):
        kinds = ["exchange.begin", "exchange.response", "exchange.completion"]
        rows = [("ok", "", {"kind": k, "body": {"request_id": "a"}}) for k in kinds]
        fake = SimpleNamespace(envelopes=lambda: rows)
        completion = rows.pop()[2]
        for status in ("rejected", "retry", "conflict", "duplicate"):
            rows.append((status, "", completion))
            view = A.View(fake)
            self.assertEqual(view.of("exchange.completion", "a"), [])
            self.assertEqual(len(view.rows), len(rows))
            self.assertFalse(store_smoke.captured(rows))
        rows.append(("ok", "", {"kind": "exchange.completion", "body": {"request_id": "b"}}))
        self.assertFalse(store_smoke.captured(rows))
        rows.append(("ok", "", completion))
        self.assertEqual(A.View(fake).of("exchange.completion", "a"), [completion])
        self.assertEqual(store_smoke.captured(rows), set(kinds))

    def test_preflight_requires_every_maskcheck_row(self):
        c = SimpleNamespace(body={"one": "first", "two": "second"}, ops_password="a", hmac_key="b", client_key="c")
        good = {"changed": True, "rules": ["synthetic-rule"]}
        for result in ([], [good], [good] * 3, [good, dict(good, changed=False)]):
            with mock.patch("subprocess.run", return_value=SimpleNamespace(stdout=json.dumps(result))):
                with self.assertRaises(H.Failure):
                    A.maskcheck(SimpleNamespace(fakearchive="fixture"), c)
        with mock.patch("subprocess.run", return_value=SimpleNamespace(stdout=json.dumps([good, good]))):
            self.assertEqual(A.maskcheck(SimpleNamespace(fakearchive="fixture"), c), ["synthetic-rule"])

    def test_scan_requires_the_exact_needle_set(self):
        named = {"fixture": 'example-"synthetic" /'}
        zero = dict(bodies=0, media_bodies=0, pieces=0, heartbeats=0)
        complete = {name: zero for name in A.canarylib.needles(named)}
        fake = mock.Mock()
        for reply in ({}, dict(complete, unexpected=zero), {k: v for k, v in complete.items() if k != "fixture/json"}):
            fake.post.return_value = reply
            with self.assertRaises(H.Failure):
                H.Fake.scan(fake, named)
        fake.post.return_value = complete
        self.assertEqual(H.Fake.scan(fake, named)["fixture"]["pieces"], 0)

    def test_invalid_requeue_output_reaches_the_management_scan(self):
        marker = "ordinary-output-marker"
        c = SimpleNamespace(management_key="synthetic", all_secrets=lambda: {}, markers={"one": marker})
        run = SimpleNamespace(base="fixture", c=c, mgmt_outputs=[], cpa=SimpleNamespace(logs=lambda: b""))
        with mock.patch.object(H, "request", side_effect=[(202, {}, b'{"job":"1"}'), (400, {}, marker.encode())]):
            A.requeue_checks(run)
        with self.assertRaisesRegex(H.Failure, "management"):
            A.scan_logs_mgmt(run, c)

    def test_start_does_not_retry_authorization_failures(self):
        for code in (401, 403):
            cpa = SimpleNamespace(proc=mock.Mock(), base="fixture", c=SimpleNamespace(management_key="synthetic"),
                                  status_refusal=None)
            cpa.proc.poll.return_value = None
            cpa._status_reply = lambda timeout, cpa=cpa: H.CPA._status_reply(cpa, timeout)
            with mock.patch.object(H, "request", return_value=(code, {}, b"")) as request:
                with self.assertRaisesRegex(H.Failure, "refused"):
                    H.wait_until(lambda: H.CPA.ready(cpa), 1, "ready")
                request.assert_called_once_with("fixture", H.STATUS, key="synthetic", timeout=5)

    def test_peer_claim_requires_peers(self):
        self.assertIn("unverified", store_smoke.peer_summary([]))
        self.assertIn("2 peers coexist", store_smoke.peer_summary(["a", "b"]))

    def test_fuse_requires_present_frozen_counters(self):
        zero = {"calls": {"before_auth": 0}}
        fuse.check_frozen([zero, zero])
        for other in ({"calls": {}}, {"calls": {"before_auth": 2}}, {"calls": {"before_auth": False}}):
            with self.assertRaises(AssertionError):
                fuse.check_frozen([zero, other])

    def test_openai_fixture_requires_success_and_new_trace(self):
        before = {"fixture_records": [{"hook": "stream_chunk"}] * 64,
                  "calls": {"stream_chunk": 3, "before_auth": 2}}
        after = {"fixture_records": before["fixture_records"][1:] + [{"hook": "before_auth"}],
                 "calls": {"stream_chunk": 4, "before_auth": 3}}
        for code, status in ((500, after), (200, before), (200, dict(after, calls=before["calls"]))):
            with mock.patch.object(A, "send_openai", return_value=(code, b"")), self.assertRaises(H.Failure):
                A.fixture_openai(SimpleNamespace(status=mock.Mock(side_effect=[before, status])))
        with mock.patch.object(A, "send_openai", return_value=(200, b"")):
            self.assertEqual(A.fixture_openai(SimpleNamespace(status=mock.Mock(side_effect=[before, after]))), after)


def received(part, rid, **body):
    return ("ok", "", {"kind": "exchange." + part, "body": {"request_id": rid, **body}})


def archive(rows):
    return A.View(SimpleNamespace(envelopes=lambda: rows))


class CaptureEvidenceTests(unittest.TestCase):
    def test_duplex_requires_all_three_turns_and_their_completion_count(self):
        rows = []
        for i in range(3):
            rows.append(received("begin", "socket", requested_model="model", input_seq=i, transport="ws",
                                 exec_session_id="fixture", body={}))
            rows.append(received("response", "socket", index=i, terminal_status="completed"))
        completion = received("completion", "socket", outcome="succeeded", responses=3)
        A.check_websocket(archive(rows + [completion]), "model", 3, duplex=True)
        for broken in (rows[:-2], rows[:-1], rows + rows[:2]):
            with self.assertRaises(H.Failure):
                A.check_websocket(archive(broken + [completion]), "model", 3, duplex=True)
        completion[2]["body"]["responses"] = 2
        with self.assertRaises(H.Failure):
            A.check_websocket(archive(rows + [completion]), "model", 3, duplex=True)

    def test_nonsteering_socket_checks_each_request_once(self):
        rows = []
        for rid in ("first", "second"):
            rows += [received("begin", rid, requested_model="model", input_seq=0, transport="ws",
                              exec_session_id="fixture", body={}),
                     received("response", rid, index=0, terminal_status="completed"),
                     received("completion", rid, outcome="succeeded", responses=1)]
        A.check_websocket(archive(rows), "model", 2)
        for index in (3, 4, 5):
            wrong = list(rows)
            wrong[index] = rows[index - 3]
            with self.assertRaises(H.Failure):
                A.check_websocket(archive(wrong), "model", 2)

    def test_plain_claude_and_pdf_are_distinct_in_either_order(self):
        plain = received("begin", "plain", requested_model="ca-claude", stream=False, body={})
        pdf = received("begin", "pdf", requested_model="ca-claude", stream=False, body={"mime": "application/pdf"})
        for rows in ([plain, pdf], [pdf, plain]):
            self.assertEqual(A.ordinary_begin(archive(rows), "ca-claude", False)["request_id"], "plain")
        with self.assertRaises(H.Failure):
            A.ordinary_begin(archive([pdf]), "ca-claude", False)

    def test_caller_assignment_is_model_specific(self):
        clients = SimpleNamespace(client_key="one", client_key_2="two")
        rows = []
        for model, key in (("ca-claude", "two"), ("ca-openai", "one")):
            fp = A.canarylib.caller_scope(key)
            rows += [received("begin", model, requested_model=model, caller_fp=fp),
                     ("ok", "", {"kind": "usage.attempt", "body": {"model": model, "caller_fp": fp}})]
        A.check_callers(archive(rows), clients)
        for index in (0, 1):
            with mock.patch.dict(rows[index][2]["body"], caller_fp=A.canarylib.caller_scope("one")):
                with self.assertRaisesRegex(H.Failure, "wrong caller"):
                    A.check_callers(archive(rows), clients)

    def test_opaque_digest_alone_does_not_prove_a_complete_response(self):
        import hashlib
        c = SimpleNamespace(markers={"thinking": "preserved"}, secret={"S1_thinking_signature": "synthetic"})
        begin = received("begin", "a", requested_model="ca-claude", stream=False)
        stub = {"$opaque": {"len": 0, "sha256": hashlib.sha256(b"synthetic").hexdigest()}}
        response = received("response", "a", body=stub)
        view = archive([begin, response])
        for text, reason in ((b"preserved", "opaque stub"), (b"other text", "thinking text missing")):
            with mock.patch.object(A, "piece_text", return_value=text), self.assertRaisesRegex(H.Failure, reason):
                A.check_thinking(view, None, c)

    def test_media_fetches_and_stored_urls_stay_bound_to_each_request(self):
        rows = []
        fetches = []
        for kind, url in (("image", "https://imgen.x.ai/xai-imgen/ca-image.jpeg"),
                          ("video_poll", "https://vidgen.x.ai/ca-ca-video-1.mp4")):
            rows += [received("begin", kind, kind=kind), received("response", kind)]
            rows[-1][2]["refs"] = [url]
            fetches.append({"request_id": kind, "url": url + "?signed", "masked_url": url})
        fake = mock.Mock()
        view = archive(rows)
        with mock.patch.object(A, "piece_text", side_effect=lambda _, refs: refs[0].encode()):
            fake.get.return_value = fetches
            self.assertEqual(A.check_fetches(view, fake), 2)
            fake.get.return_value = fetches[:1]
            with mock.patch.object(H, "wait_until", side_effect=lambda fn, *_: fn() or []):
                with self.assertRaises(H.Failure):
                    A.check_fetches(view, fake)
            fake.get.return_value = fetches
            rows[-1][2]["refs"] = rows[1][2]["refs"]
            with self.assertRaisesRegex(H.Failure, "corresponding response"):
                A.check_fetches(view, fake)


class MemoryTests(unittest.TestCase):
    def test_memory_requires_real_samples_under_load_and_the_applied_limit(self):
        good = {"runtime": {"sys": 150, "mem_limit": 768 << 20}}
        self.assertEqual(A.memory_peaks([(False, 100), (True, 80)], [good]), (100, 150))
        for bad in ({}, {"sys": 0, "mem_limit": 768 << 20}, {"sys": 20}, {"sys": 20, "mem_limit": 128 << 20}):
            with self.assertRaises(H.Failure):
                A.runtime_bytes({"runtime": bad})
        for samples, beats in (([], [good]), ([(False, 100)], [good]), ([(True, 100)], [])):
            with self.assertRaises(H.Failure):
                A.memory_peaks(samples, beats)

    def test_memory_sampler_propagates_a_failed_poll(self):
        import threading
        cpa = mock.Mock()
        cpa.status.side_effect = H.Failure("unavailable status")
        with self.assertRaisesRegex(H.Failure, "unavailable status"):
            A.sample_memory(cpa, threading.Event(), threading.Event(), [])
        cpa.status.assert_called_once()

    def test_prompts_require_fresh_exchanges_with_size_content_and_budget_evidence(self):
        text = {"raw_len": 100200, "items": [{"f": {"type": "text"}, "p": "h"}], "n": 1}
        begin = received("begin", "r", requested_model="ca-claude-big", stream=False, body=text)
        begin[2].update(key="new", refs=["h"])
        rows = [begin, received("attempt", "r"), received("response", "r", body={"items": [{}], "n": 1}),
                received("completion", "r", begin_written=True, responses=1, outcome="succeeded")]
        view = archive(rows)
        A.check_prompts(view, set(), [100000], 0)
        for sample, previous, sizes, budget, image in ((archive([]), set(), [100000], 0, False),
                                                       (view, {"new"}, [100000], 0, False),
                                                       (view, set(), [500000], 0, False),
                                                       (view, set(), [100000], 1, False),
                                                       (view, set(), [100000], 0, True)):
            with self.assertRaises(H.Failure):
                A.check_prompts(sample, previous, sizes, budget, image)
        begin[2]["refs"] = []
        begin[2]["body"]["body"] = {"raw_len": 100200, "n": 0, "dropped": "body_budget"}
        A.check_prompts(view, set(), [100000], 1)
        with self.assertRaisesRegex(H.Failure, "markers"):
            A.check_prompts(view, set(), [100000], 0)


class MeasurementTests(unittest.TestCase):
    def test_unsuccessful_load_workers_cannot_supply_measurements(self):
        for failure, exception in (((500, b""), H.Failure), (TimeoutError("test"), TimeoutError)):
            measure = mock.Mock()
            with mock.patch.object(A, "send_claude", side_effect=lambda *_a, **_kw: self.send(failure)), \
                 mock.patch.object(A, "big_text", return_value="large"), mock.patch.object(A.time, "sleep"):
                with self.assertRaises(exception):
                    A.under_load(None, None, measure)
            measure.assert_not_called()

    @staticmethod
    def send(result):
        if isinstance(result, Exception):
            raise result
        return result

    def test_each_latency_request_requires_a_nonempty_successful_stream(self):
        for code, mime, data in ((500, "text/event-stream", b"error"), (200, "text/html", b"html"),
                                 (200, "text/event-stream", b"")):
            resp = mock.Mock(status=code)
            resp.getheader.return_value = mime
            resp.read1.side_effect = [data, b""]
            with mock.patch("http.client.HTTPConnection") as connect, mock.patch.object(H, "client_headers", return_value={}):
                connect.return_value.getresponse.return_value = resp
                with self.assertRaises(H.Failure):
                    A.chunk_gaps("http://127.0.0.1:1", SimpleNamespace(markers={"request": "test"}), n=1)
                connect.return_value.close.assert_called_once()

    def test_timing_floor_counts_only_actual_measurements(self):
        n = A.TTFB_SAMPLES * len(A.TTFB_SIZES)
        actual = {"body": {"hook_micros": {"before_auth": 2, "stream_chunk": 3}}}
        missing = {"body": {}}
        with self.assertRaises(H.Failure):
            A.measured_hooks([actual] * (n - 1) + [missing, {"body": {"hook_micros": {}}}])
        self.assertEqual(A.measured_hooks([actual] * n + [missing]), ([5] * n, 1))

    def test_blackhole_requires_fresh_backlog_and_hook_progress(self):
        def status(second, pending, calls):
            return {"snapshot_at": f"1970-01-01T00:00:0{second}Z", "outbox": {"pending": pending},
                    "calls": {"before_auth": calls}, "hook_p50_us": {"before_auth": 0},
                    "hook_p99_us": {"before_auth": 1}}
        initial, held = status(2, 0, 10), status(4, 5, 20)
        since = 3 * 10**9
        self.assertEqual(A.blackhole_measurements(initial, held, since), 5)
        for first, last in [(initial, status(3, 5, 20)), (status(2, 5, 10), held), (initial, status(4, 0, 20)),
                            (initial, status(4, 5, 10)), (initial, dict(held, hook_p50_us={})),
                            (dict(initial, hook_p99_us={}), held)]:
            with self.assertRaises(H.Failure):
                A.blackhole_measurements(first, last, since)
        run = SimpleNamespace(status=mock.Mock(side_effect=[status(1, 0, 1), status(2, 4, 9), initial]))
        with mock.patch.object(H.time, "sleep"):
            self.assertEqual(A.fresh_empty_snapshot(run, 10**9), initial)
        self.assertEqual(run.status.call_count, 3)


class OutboxEvidenceTests(unittest.TestCase):
    def test_raw_and_decoded_scans_identify_their_sampling_phase(self):
        c = SimpleNamespace(all_secrets=lambda: {"one": "synthetic-secret"},
                            markers={"ordinary": "expected", "media": "elsewhere"})
        for sample in ("live outbox copy", "stopped outbox"):
            A.check_outbox_bytes(b"", b"expected", c, sample)
            for raw, decoded in ((b"synthetic-secret", b"expected"), (b"", b"synthetic-secret expected"), (b"", b"")):
                with self.assertRaisesRegex(H.Failure, sample):
                    A.check_outbox_bytes(raw, decoded, c, sample)
