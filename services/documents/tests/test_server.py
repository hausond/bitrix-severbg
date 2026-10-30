"""Настоящий Uvicorn: служебные эндпоинты отвечают во время долгого распознавания,
а открытое keep-alive соединение (как вкладка браузера) не вешает сервис.
"""

import socket
import threading
import time
from collections.abc import Iterator

import httpx
import pytest
import uvicorn

from documents.main import create_app
from tests.fakes import TOKEN, FakeRecognizer, settings


@pytest.fixture
def server() -> Iterator[tuple[str, FakeRecognizer]]:
    rec = FakeRecognizer(frozenset({"passport", "tesseract", "pdf"}))
    rec.release = threading.Event()
    app = create_app(settings(), {"video-access": TOKEN}, recognizer=rec)
    sock = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    sock.bind(("127.0.0.1", 0))
    port = sock.getsockname()[1]
    srv = uvicorn.Server(
        uvicorn.Config(app, log_config=None, access_log=False, timeout_keep_alive=60)
    )
    thread = threading.Thread(target=srv.run, kwargs={"sockets": [sock]}, daemon=True)
    thread.start()
    deadline = time.monotonic() + 10
    while not srv.started:
        assert time.monotonic() < deadline, "сервер не запустился"
        time.sleep(0.02)
    try:
        yield f"http://127.0.0.1:{port}", rec
    finally:
        rec.release.set()
        srv.should_exit = True
        thread.join(10)
        sock.close()


def test_service_answers_during_recognition_and_idle_keepalive(
    server: tuple[str, FakeRecognizer],
) -> None:
    base, rec = server
    host, port = base.removeprefix("http://").split(":")

    # «Вкладка браузера»: соединение открыто, первый запрос выполнен, дальше — тишина.
    idle = socket.create_connection((host, int(port)), timeout=5)
    idle.sendall(
        f"GET /healthz HTTP/1.1\r\nHost: {host}\r\nConnection: keep-alive\r\n\r\n".encode()
    )
    assert b"200 OK" in idle.recv(4096)
    # Полуотправленный запрос на том же сервере — ещё одно «висящее» соединение.
    half = socket.create_connection((host, int(port)), timeout=5)
    half.sendall(b"POST /v1/passport HTTP/1.1\r\nHost: x\r\nContent-Length: 100\r\n\r\npart")

    result: dict[str, int] = {}

    def recognize() -> None:
        r = httpx.post(
            f"{base}/v1/passport",
            content=b"img",
            headers={"Authorization": f"Bearer {TOKEN}"},
            timeout=20,
        )
        result["status"] = r.status_code

    worker = threading.Thread(target=recognize)
    worker.start()
    assert rec.started.wait(5), "распознавание не началось"

    with httpx.Client(timeout=2) as c:
        for path in ("/healthz", "/readyz", "/metrics"):
            started = time.monotonic()
            assert c.get(f"{base}{path}").status_code == 200
            assert time.monotonic() - started < 1.5

    rec.release.set()  # type: ignore[union-attr]
    worker.join(10)
    assert result["status"] == 200
    idle.close()
    half.close()
