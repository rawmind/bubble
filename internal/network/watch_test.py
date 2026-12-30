import importlib.util
import os
import socket
import ssl
import struct
import unittest

spec = importlib.util.spec_from_file_location("watch", os.path.join(os.path.dirname(os.path.abspath(__file__)), "watch.py"))
watch = importlib.util.module_from_spec(spec)
spec.loader.exec_module(watch)

SYN, ACK, FIN, RST = 2, 16, 1, 4
KEY = ("10.4.7.2", 5000, "140.82.112.3", 443, 6)


def ip(proto, body):
    return struct.pack("!BBHHHBBH4s4s", 0x45, 0, 20 + len(body), 1, 0, 64, proto, 0,
                       socket.inet_aton("10.4.7.2"), socket.inet_aton("140.82.112.3")) + body


def tcp(seq, flags, payload=b"", ack=9000, sport=5000, dport=443):
    return ip(6, struct.pack("!HHIIBBHHH", sport, dport, seq, ack, 5 << 4, flags, 1000, 0, 0) + payload)


def hello(name):
    context = ssl.create_default_context()
    out = ssl.MemoryBIO()
    conn = context.wrap_bio(ssl.MemoryBIO(), out, server_hostname=name)
    try:
        conn.do_handshake()
    except ssl.SSLWantReadError:
        pass
    return out.read()


def raw_hello(name):
    ext = struct.pack("!HHHBH", 0, len(name) + 5, len(name) + 3, 0, len(name)) + name
    body = b"\3\3" + b"r" * 32 + b"\0" + b"\0\2\x13\1" + b"\1\0" + struct.pack("!H", len(ext)) + ext
    shake = b"\1" + len(body).to_bytes(3, "big") + body
    return b"\x16\3\1" + struct.pack("!H", len(shake)) + shake


class WatchTest(unittest.TestCase):
    def setUp(self):
        self.lines = []
        self.watcher = watch.Watcher(self.lines.append)

    def feed(self, *packets, now=100.0):
        for p in packets:
            self.watcher.packet(now, p)

    def test_names_sizes_and_order(self):
        data = hello("github.com")
        self.feed(tcp(99, SYN, ack=0), tcp(100, ACK), tcp(100, ACK, data))
        self.assertEqual(self.lines, ["bubble-seen 100.000 open 10.4.7.2:5000 tcp github.com 140.82.112.3 443 0 0"])
        self.feed(tcp(5100, ACK | FIN, ack=16000))
        self.assertEqual(self.watcher.sweep(101), [KEY])
        self.watcher.counted(101, False, KEY, 5, True, 5 << 30, 7000)
        self.assertEqual(len(self.lines), 1)
        self.watcher.counted(101, False, KEY, watch.TIME_WAIT, True, 5 << 30, 7000)
        self.assertEqual(self.lines[1], "bubble-seen 100.000 end 10.4.7.2:5000 tcp github.com 140.82.112.3 443 5368709120 7000")
        self.assertEqual(self.watcher.flows[6], {})

    def test_hello_in_pieces_and_out_of_order(self):
        data = hello("registry.npmjs.org")
        self.feed(tcp(0xFFFFFFFF, SYN), tcp(60, ACK, data[60:]))
        self.assertEqual(self.lines, [])
        self.feed(tcp(0, ACK, data[:70]))
        self.assertIn(" registry.npmjs.org ", self.lines[0])

    def test_every_split_of_a_hello_waits_for_the_rest(self):
        data = raw_hello(b"a.example")
        for n in range(1, len(data)):
            self.assertIsNone(watch.find_name(data[:n]), n)
        self.assertEqual(watch.find_name(data), b"a.example")

    def test_http_and_unknown_protocols(self):
        self.feed(tcp(9, SYN, dport=80), tcp(10, ACK, b"GET /secret HTTP/1.1\r\nHost: Example.com:80\r\n\r\n", dport=80))
        self.assertIn(" example.com 140.82.112.3 80 ", self.lines[0])
        self.assertNotIn("secret", self.lines[0])
        self.feed(tcp(9, SYN, dport=22), tcp(10, ACK, b"SSH-2.0-x\r\n", dport=22))
        self.assertIn(" tcp - 140.82.112.3 22 ", self.lines[1])

    def test_names_cannot_forge_lines(self):
        self.feed(tcp(9, SYN), tcp(10, ACK, raw_hello(b"x\nbubble-seen 1 \x1b[31m%")))
        self.assertEqual(len(self.lines), 1)
        self.assertIn(" x%0Abubble-seen%201%20%1B%5B31m%25 ", self.lines[0])

    def test_quiet_and_refused_connections(self):
        self.feed(tcp(9, SYN), tcp(9, SYN), tcp(9, SYN, sport=6000), tcp(10, ACK))
        self.watcher.sweep(103)
        self.assertEqual([l.split()[2] for l in self.lines], ["open"])
        self.watcher.sweep(130)
        self.assertEqual([l.split()[2] for l in self.lines], ["open", "fail"])

    def test_udp_is_logged_once(self):
        p = ip(17, struct.pack("!HHHH", 5000, 443, 8, 0))
        self.feed(p, p)
        self.assertEqual(self.lines, ["bubble-seen 100.000 open 10.4.7.2:5000 udp - 140.82.112.3 443 0 0"])

    def test_garbage_never_raises(self):
        good = tcp(10, ACK, raw_hello(b"a.example"))
        for i in range(len(good)):
            self.feed(tcp(9, SYN), good[:i])
            for value in (0, 1, 127, 255):
                self.feed(tcp(9, SYN), good[:i] + bytes([value]) + good[i + 1:])
        for blob in (b"\x16\3\1\0\0" * 9, b"\x16\3\1\0\5\1\0\0\1\0", b"GET ", b"\x16"):
            watch.find_name(blob)

    def test_flows_are_bounded(self):
        for port in range(1, watch.MAX_FLOWS[6] + 100):
            self.feed(tcp(9, SYN, sport=port))
        self.assertEqual(len(self.watcher.flows[6]), watch.MAX_FLOWS[6])

    def test_netlink_messages(self):
        field = watch.attribute(9, b"packet")
        body = b"\0" * 4 + watch.attribute(1, b"abcd") + field
        message = struct.pack("=IHHII", 16 + len(body), 4 << 8, 0, 0, 0) + body
        self.assertEqual(list(watch.packets(message * 2)), [b"packet"] * 2)
        for i in range(len(message)):
            list(watch.packets(message[:i]))


    def test_a_flood_of_udp_leaves_tcp_alone(self):
        self.feed(tcp(9, SYN), tcp(10, ACK, raw_hello(b"a.example")))
        for port in range(1, watch.MAX_FLOWS[17] + 100):
            self.feed(ip(17, struct.pack("!HHHH", port, 443, 8, 0)))
        self.assertEqual(len(self.watcher.flows[17]), watch.MAX_FLOWS[17])
        self.watcher.counted(200, True, KEY, 0, True, 5, 6)
        self.assertEqual(self.lines[-1].split()[2], "end")

    def test_udp_sizes_come_from_the_kernel(self):
        self.feed(ip(17, struct.pack("!HHHH", 5000, 443, 8, 0)))
        self.watcher.counted(140, True, KEY[:4] + (17,), 0, False, 50, 60)
        self.assertTrue(self.lines[1].endswith(" end 10.4.7.2:5000 udp - 140.82.112.3 443 50 60"))

    def test_refused_connection_and_reused_port(self):
        self.feed(tcp(9, SYN))
        self.watcher.counted(101, True, KEY, 0, False, 40, 40)
        self.assertEqual(self.lines, [])
        self.watcher.counted(110, True, KEY, 0, False, 40, 40)
        self.assertEqual([l.split()[2] for l in self.lines], ["fail"])

    def test_slow_answer_is_not_a_failure(self):
        self.feed(tcp(9, SYN))
        self.assertEqual(self.watcher.sweep(121), [KEY])
        self.feed(tcp(10, ACK), tcp(10, ACK, raw_hello(b"a.example")), now=122)
        self.feed(tcp(900, ACK | FIN), now=130)
        self.watcher.counted(131, False, KEY, watch.TIME_WAIT, True, 1 << 30, 7)
        self.assertEqual([l.split()[2] for l in self.lines], ["fail", "open", "end"])
        self.assertIn(" a.example ", self.lines[1])
        self.assertTrue(self.lines[2].endswith(" 1073741824 7"))

    def test_the_kernel_knows_connections_whose_packets_were_not_copied(self):
        self.feed(tcp(9, SYN), tcp(9, SYN, sport=6000))
        self.watcher.sweep(121)
        self.watcher.counted(121, False, KEY, 3, True, 50, 60)
        self.watcher.counted(121, False, KEY[:1] + (6000,) + KEY[2:], 1, False, 50, 0)
        self.watcher.counted(200, True, KEY, 0, True, 5000, 6000)
        self.watcher.counted(200, True, KEY[:1] + (6000,) + KEY[2:], 0, False, 50, 0)
        self.assertEqual([l.split()[2] for l in self.lines], ["fail", "fail", "open", "end"])
        self.assertTrue(self.lines[3].endswith(" 5000 6000"))
        self.assertEqual(self.watcher.flows[6], {})

    def test_dropped_sizes_are_reported(self):
        self.feed(tcp(9, SYN), tcp(10, ACK, raw_hello(b"a.example")), tcp(70000, SYN), now=100)
        self.watcher.sweep(101)
        self.assertEqual(self.lines[-1], "bubble-seen lost 100.000")
        for port in range(6000, 6000 + watch.MAX_FLOWS[6]):
            self.feed(tcp(9, SYN, sport=port), now=102)
        self.watcher.sweep(103)
        self.assertEqual(self.lines[-1], "bubble-seen lost 102.000")

    def test_unanswered_questions_stop(self):
        self.feed(tcp(9, SYN), tcp(10, ACK | FIN))
        self.assertEqual(self.watcher.sweep(101), [KEY])
        self.watcher.counted(150, False, KEY, 5, True, 1, 1)
        self.assertEqual(self.watcher.sweep(205), [KEY])
        self.assertEqual(self.watcher.sweep(211), [])
        self.assertEqual(self.watcher.flows[6], {})

    def test_connections_into_the_sandbox_are_left_out(self):
        self.feed(tcp(9, SYN | ACK), tcp(10, ACK, b"x"))
        self.watcher.sweep(130)
        self.assertEqual(self.lines, [])

    def test_unfinished_names_do_not_pile_up(self):
        for port in range(1, 4000):
            self.feed(tcp(9, SYN, sport=port), tcp(10, ACK, b"\x16\3\1\x40\0\1\0\x3f\xf0" + b"x" * 7000, sport=port))
        self.assertLessEqual(self.watcher.held, watch.MAX_HELD)
        self.assertGreater(self.watcher.held, 0)
        self.watcher.sweep(150)
        self.assertEqual(self.watcher.held, 0)
        self.assertEqual(len(self.lines), 3999)

    def test_missing_lines_are_reported(self):
        for n in range(watch.LINE_BURST + 5):
            self.feed(ip(17, struct.pack("!HHHH", n % 60000 + 1, 443, 8, 0)))
        self.assertEqual(len(self.lines), watch.LINE_BURST)
        self.watcher.sweep(101)
        self.assertEqual(self.lines[-1], "bubble-seen lost 100.000")
        self.feed(ip(17, struct.pack("!HHHH", 61000, 443, 8, 0)))
        self.assertIn(":61000 ", self.lines[-1])

    def test_conntrack_messages(self):
        asked = watch.question(KEY)
        both = dict(watch.attributes(asked[20:]))[1]
        def count(n):
            return watch.attribute(1, struct.pack("!Q", 1)) + watch.attribute(2, struct.pack("!Q", n))
        body = b"\0" * 4 + watch.attribute(0x8001, both) + watch.attribute(0x8004, watch.attribute(0x8001, watch.attribute(1, b"\7")))
        body += watch.attribute(3, struct.pack("!I", 0x18E))
        body += watch.attribute(0x8009, count(5 << 30)) + watch.attribute(0x800A, count(7))
        message = struct.pack("=IHHII", 16 + len(body), 1 << 8 | 2, 0, 0, 0) + body
        self.assertEqual(list(watch.counters(message * 2)), [(True, KEY, 7, True, 5 << 30, 7)] * 2)
        for i in range(len(message)):
            list(watch.counters(message[:i]))
        self.assertEqual(list(watch.counters(struct.pack("=IHHIIi", 36, 2, 0, 0, 0, -2) + asked[:16])), [])


if __name__ == "__main__":
    unittest.main()
