"""test_monitor.py — фоновые службы сервиса parking (monitor.py). HTTP-часть — test_api.py."""

import time
import unittest

from parking.monitor import BackgroundMonitor, BackgroundServices


class TestBackgroundServices(unittest.TestCase):
    def test_monitor_lifecycle(self):
        called = {"cams": 0, "deals": 0}

        def fake_cams():
            called["cams"] += 1

        def fake_deals():
            called["deals"] += 1
            return 1

        logs = []
        monitor = BackgroundMonitor(
            check_cameras_fn=fake_cams,
            refresh_deals_fn=fake_deals,
            interval=1,
            get_setting_fn=lambda k, d: "1" if k == "deals_refresh_sec" else d,
            log_fn=lambda lvl, src, msg: logs.append((lvl, src, msg)),
        )

        self.assertFalse(monitor.is_alive())
        monitor.start()
        self.assertTrue(monitor.is_alive())

        # Дадим отработать 1.2 с
        time.sleep(1.2)
        monitor.stop(timeout=2.0)
        self.assertFalse(monitor.is_alive())

        self.assertGreaterEqual(called["cams"], 1)

    def test_services_coordinator(self):
        class DummyWorker:
            def __init__(self):
                self.started = False
                self.stopped = False
                self.thread = None

            def start(self):
                self.started = True

            def stop(self):
                self.stopped = True

            def is_alive(self):
                return self.started and not self.stopped

        w1 = DummyWorker()
        w2 = DummyWorker()
        coord = BackgroundServices(monitor=w1, scheduler=w2)

        coord.start_all()
        self.assertTrue(w1.started)
        self.assertTrue(w2.started)

        st = coord.status()
        self.assertIn("monitor_alive", st)
        self.assertIn("scheduler_alive", st)

        coord.stop_all()
        self.assertTrue(w1.stopped)
        self.assertTrue(w2.stopped)


if __name__ == "__main__":
    unittest.main()
