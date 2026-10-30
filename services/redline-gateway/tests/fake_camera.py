"""Фальшивый сервер камеры Redline для юнит- и интеграционных тестов."""

from __future__ import annotations

import json
import threading
from http.server import BaseHTTPRequestHandler, HTTPServer
from typing import Any


class FakeCameraHandler(BaseHTTPRequestHandler):
    """Обработчик протокола камеры Redline: Digest auth, CSRF-токен, cookies, AddedPlates/Plates."""

    server: FakeCameraServer

    def log_message(self, format_str: str, *args: Any) -> None:
        # Подавляем стандартный вывод логов http.server
        pass

    def do_POST(self) -> None:
        length = int(self.headers.get("Content-Length", 0))
        body_bytes = self.rfile.read(length) if length > 0 else b""
        path = self.path

        self.server.requests.append(
            {"path": path, "headers": dict(self.headers), "body": body_bytes}
        )

        if self.server.simulate_timeout or (
            self.server.simulate_timeout_on_add and path == "/API/AI/Plates/Add"
        ):
            # Эмуляция обрыва соединения / таймаута
            self.close_connection = True
            return

        if path == "/API/Web/Login":
            self._handle_login(body_bytes)
        elif path == "/API/AI/PlateGroup/Get":
            self._send_json(200, {"result": "success", "data": {"GroupsId": [1]}})
        elif path == "/API/AI/AddedPlates/GetId":
            self._handle_get_id(body_bytes)
        elif path == "/API/AI/AddedPlates/GetById":
            self._handle_get_by_id(body_bytes)
        elif path == "/API/AI/Plates/Add":
            self._handle_add(body_bytes)
        elif path == "/API/AI/Plates/Modify":
            self._handle_modify(body_bytes)
        elif path == "/API/AI/Plates/Remove":
            self._handle_remove(body_bytes)
        else:
            self._send_json(200, {"result": "success", "data": {}})

    def _handle_login(self, body_bytes: bytes) -> None:
        auth = self.headers.get("Authorization", "")
        if not auth or not auth.startswith("Digest "):
            # Отправляем 401 challenge
            self.send_response(401)
            self.send_header(
                "WWW-Authenticate",
                'Digest realm="device", nonce="testnonce123456", qop="auth", userhash="true"',
            )
            self.send_header("Content-Type", "application/json")
            self.end_headers()
            self.wfile.write(b'{"result":"failed","error_code":"no_login"}')
            return

        if self.server.fail_login:
            # Эмуляция неверного пароля и кулдауна
            self._send_json(
                200,
                {
                    "result": "failed",
                    "error_code": "login_failed_or_block",
                    "block_remain_time": 180,
                },
            )
            return

        # Успешный вход
        self.send_response(200)
        self.send_header("X-csrftoken", "fake-token-777, extra-info")
        self.send_header("Set-Cookie", "session=fake-session-cookie-123; path=/")
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(b'{"result":"success","data":{}}')

    def _handle_get_id(self, body_bytes: bytes) -> None:
        plates = list(self.server.plates.keys())
        self._send_json(
            200,
            {"version": "0.8.0", "data": {"Result": 0, "Count": len(plates), "PlatesId": plates}},
        )

    def _handle_get_by_id(self, body_bytes: bytes) -> None:
        try:
            req = json.loads(body_bytes.decode("utf-8"))
        except Exception:
            req = {}
        ids = req.get("data", {}).get("PlatesId", [])
        infos = []
        for p in ids:
            if p in self.server.plates:
                infos.append(self.server.plates[p])
        self._send_json(
            200,
            {"version": "0.8.0", "data": {"Result": 0, "Count": len(infos), "PlateInfo": infos}},
        )

    def _handle_add(self, body_bytes: bytes) -> None:
        if self.server.return_code_for_add is not None:
            self._send_json(
                200,
                {"data": {"Result": [self.server.return_code_for_add]}},
            )
            return

        try:
            req = json.loads(body_bytes.decode("utf-8"))
        except Exception:
            req = {}
        infos = req.get("data", {}).get("PlateInfo", [])
        codes = []
        for info in infos:
            pid = info.get("Id", "")
            if pid in self.server.plates:
                codes.append(-2)  # Номер уже есть
            else:
                self.server.plates[pid] = info
                codes.append(0)
        self._send_json(200, {"data": {"Result": codes}})

    def _handle_modify(self, body_bytes: bytes) -> None:
        try:
            req = json.loads(body_bytes.decode("utf-8"))
        except Exception:
            req = {}
        infos = req.get("data", {}).get("PlateInfo", [])
        for info in infos:
            pid = info.get("Id", "")
            if pid in self.server.plates:
                self.server.plates[pid].update(info)
        self._send_json(200, {"data": {"Result": [0]}})

    def _handle_remove(self, body_bytes: bytes) -> None:
        try:
            req = json.loads(body_bytes.decode("utf-8"))
        except Exception:
            req = {}
        infos = req.get("data", {}).get("PlateInfo", [])
        for info in infos:
            pid = info.get("Id", "")
            self.server.plates.pop(pid, None)
        self._send_json(200, {"data": {"Result": [0]}})

    def _send_json(self, status: int, data: dict[str, Any]) -> None:
        body = json.dumps(data).encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)


class FakeCameraServer(HTTPServer):
    """HTTP сервер-заглушка камеры Redline."""

    def __init__(self, host: str = "127.0.0.1", port: int = 0) -> None:
        super().__init__((host, port), FakeCameraHandler)
        self.requests: list[dict[str, Any]] = []
        self.plates: dict[str, dict[str, Any]] = {}
        self.fail_login: bool = False
        self.simulate_timeout: bool = False
        self.simulate_timeout_on_add: bool = False
        self.return_code_for_add: int | None = None
        self._thread = threading.Thread(target=self.serve_forever, daemon=True)
        self._thread.start()

    @property
    def url(self) -> str:
        host = self.server_address[0]
        if isinstance(host, bytes):
            host = host.decode("ascii")
        return f"http://{host}:{self.server_port}"

    def shutdown_server(self) -> None:
        self.shutdown()
        self.server_close()
        self._thread.join(timeout=2.0)
