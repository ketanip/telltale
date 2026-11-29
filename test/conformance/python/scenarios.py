"""Capture scenarios for the Telltale conformance suite (Python SDK).

Usage: uv run python run.py <port> <scenario>   (run.py is the launcher; this module holds the scenarios)

Every scenario initialises the SDK against the capture server, does its work,
then flushes and closes the client so everything is sent.
"""
import sentry_sdk
from sentry_sdk.crons import capture_checkin, monitor
from sentry_sdk.crons.consts import MonitorStatus

PUBLIC_KEY = "0a1b2c3d4e5f60718293a4b5c6d7e8f9"
RELEASE = "py-app@1.0.0"


def scrub(event, hint):
    """Drop stack frames that belong to the launcher (run.py) so no machine-specific paths or
    module globals end up in the fixtures; scenario frames live under the fake path /app."""
    def keep(frame):
        return str(frame.get("abs_path", "")).startswith("/app/")

    for ex in (event.get("exception") or {}).get("values", []):
        st = ex.get("stacktrace")
        if st:
            st["frames"] = [f for f in st["frames"] if keep(f)]
    for th in (event.get("threads") or {}).get("values", []):
        st = th.get("stacktrace")
        if st:
            st["frames"] = [f for f in st["frames"] if keep(f)]
    return event


def init(port, **opts):
    base = dict(
        dsn=f"http://{PUBLIC_KEY}@127.0.0.1:{port}/1",
        release=RELEASE,
        environment="production",
        server_name="conformance-host",
        before_send=scrub,
    )
    base.update(opts)
    sentry_sdk.init(**base)


def finish():
    sentry_sdk.flush(timeout=5)
    client = sentry_sdk.get_client()
    client.close(timeout=5)


def sc_exception(port):
    init(port)
    sentry_sdk.set_tag("feature", "checkout")
    sentry_sdk.set_tag("region", "eu-test")
    sentry_sdk.set_user({"id": "user-1001", "email": "jane.doe@example.com", "ip_address": "203.0.113.7"})
    sentry_sdk.set_context("order", {"order_id": "ord-42", "total_cents": 1999})
    sentry_sdk.set_extra("cart_items", 3)
    sentry_sdk.add_breadcrumb(category="auth", message="user logged in", level="info")
    sentry_sdk.add_breadcrumb(category="http", message="GET /cart", level="info", data={"status_code": 200})
    sentry_sdk.add_breadcrumb(category="ui.click", message="button#pay", level="info")

    def charge_card(amount):
        raise ValueError(f"card declined for amount {amount}")

    try:
        charge_card(1999)
    except ValueError:
        sentry_sdk.capture_exception()
    finish()


def sc_message(port):
    init(port)
    sentry_sdk.capture_message("disk usage above threshold", level="warning")
    finish()


def sc_custom_fingerprint(port):
    init(port)
    with sentry_sdk.new_scope() as scope:
        scope.fingerprint = ["payment-gateway", "timeout"]
        try:
            raise TimeoutError("gateway timed out")
        except TimeoutError:
            sentry_sdk.capture_exception()
    finish()


def sc_cron_checkin(port):
    init(port)
    cid = capture_checkin(
        monitor_slug="nightly-report",
        status=MonitorStatus.IN_PROGRESS,
        monitor_config={"schedule": {"type": "crontab", "value": "0 2 * * *"}, "timezone": "UTC",
                        "checkin_margin": 5, "max_runtime": 30, "failure_issue_threshold": 2,
                        "recovery_threshold": 1},
    )
    capture_checkin(monitor_slug="nightly-report", check_in_id=cid, status=MonitorStatus.OK, duration=12.5)
    finish()


def sc_cron_checkin_error(port):
    init(port)
    cid = capture_checkin(monitor_slug="nightly-report", status=MonitorStatus.IN_PROGRESS)
    capture_checkin(monitor_slug="nightly-report", check_in_id=cid, status=MonitorStatus.ERROR, duration=3.0)
    finish()


def sc_cron_monitor_decorator(port):
    init(port)

    @monitor(monitor_slug="hourly-sync", monitor_config={"schedule": {"type": "interval", "value": 1, "unit": "hour"}})
    def job():
        return "done"

    job()

    @monitor(monitor_slug="hourly-sync")
    def failing_job():
        raise RuntimeError("sync failed")

    try:
        failing_job()
    except RuntimeError:
        pass
    finish()


def sc_sessions(port):
    init(port)
    sentry_sdk.start_session()
    sentry_sdk.capture_message("session ok")
    sentry_sdk.end_session()
    finish()


def sc_sessions_crashed(port):
    import sys
    init(port)
    sentry_sdk.set_user({"id": "user-2002"})
    sentry_sdk.start_session()
    try:
        raise RuntimeError("fatal crash")
    except RuntimeError:
        # What the interpreter does for an unhandled exception: the SDK's excepthook
        # integration captures it with mechanism handled=false, which crashes the session.
        sys.excepthook(*sys.exc_info())
    sentry_sdk.end_session()
    finish()


def sc_transaction(port):
    init(port, traces_sample_rate=1.0)
    with sentry_sdk.start_span(name="checkout-flow", attributes={"sentry.op": "task"}):
        with sentry_sdk.start_span(name="db query", attributes={"sentry.op": "db"}):
            pass
    finish()


def sc_attachment(port):
    init(port)
    with sentry_sdk.new_scope() as scope:
        scope.add_attachment(bytes=b"made-up attachment contents\n", filename="notes.txt", content_type="text/plain")
        try:
            raise KeyError("missing-key")
        except KeyError:
            sentry_sdk.capture_exception()
    finish()


def sc_feedback(port):
    # sentry-python 3.0.1 has no user-feedback API (no capture_feedback). Build the same
    # envelope item the browser/JS SDKs send, using the SDK's own Envelope class and transport.
    import uuid
    from datetime import datetime, timezone
    from sentry_sdk.envelope import Envelope, Item, PayloadRef

    init(port)
    event_id = uuid.uuid4().hex
    payload = {
        "event_id": event_id,
        "timestamp": datetime.now(timezone.utc).isoformat(),
        "platform": "python",
        "level": "info",
        "release": RELEASE,
        "environment": "production",
        "contexts": {"feedback": {
            "message": "The pay button does nothing",
            "contact_email": "jane.doe@example.com",
            "name": "Jane Doe",
            "source": "api",
        }},
    }
    envelope = Envelope(headers={"event_id": event_id, "sent_at": payload["timestamp"]})
    envelope.add_item(Item(payload=PayloadRef(json=payload), type="feedback"))
    sentry_sdk.get_client().transport.capture_envelope(envelope)
    finish()


def sc_log(port):
    init(port)
    from sentry_sdk import logger as sentry_logger
    sentry_logger.info("user {user} signed in", user="user-1001")
    sentry_logger.error("payment failed")
    finish()


def sc_metric(port):
    init(port)
    sentry_sdk.metrics.count("checkout.completed", 1, attributes={"plan": "pro"})
    sentry_sdk.metrics.distribution("checkout.duration", 123.4, unit="millisecond")
    finish()


def _gz(port, algo=None, level=None):
    exp = {}
    if level is not None:
        exp["transport_compression_level"] = level
    if algo is not None:
        exp["transport_compression_algo"] = algo
    init(port, _experiments=exp)
    sentry_sdk.capture_message("compression check", level="info")
    finish()


def sc_compression_gzip(port):
    _gz(port, algo="gzip")


def sc_compression_none(port):
    # level 0 disables compression in the transport
    _gz(port, algo="gzip", level=0)


def sc_compression_br(port):
    _gz(port, algo="br")


SCENARIOS = {n[3:]: f for n, f in list(globals().items()) if n.startswith("sc_")}
