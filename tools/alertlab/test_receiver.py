import http.client
from contextlib import closing
import io
import json
import threading
import unittest

from receiver import receiver


class TestReceiver(unittest.TestCase):
    def test_loopback_and_duplicate(self):
        output = io.StringIO()
        with receiver(0, output) as server:
            self.assertEqual(server.server_address[0], "127.0.0.1")
            thread = threading.Thread(target=server.serve_forever)
            thread.start()
            try:
                def post(key, doc):
                    with closing(http.client.HTTPConnection(*server.server_address, timeout=2)) as conn:
                        conn.request("POST", "/alerts", json.dumps(doc), {"X-Alert-ID": key})
                        res = conn.getresponse()
                        return res.status, json.loads(res.read())["code"]

                payload = {"msg_type": "text", "content": {"text": "首次告警"}, "sign": "secret"}
                for _ in range(2):
                    self.assertEqual(post("a"*32 + ".initial", payload), (200, 0))
                self.assertEqual(post("bad", {}), (400, 1))
                self.assertEqual(output.getvalue().count("首次告警"), 1)
                self.assertNotIn("secret", output.getvalue())
            finally:
                server.shutdown()
                thread.join()
