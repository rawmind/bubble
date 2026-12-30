import errno
import os
import select
import socket
import struct
import sys
import time

MAX_FLOWS = {6: 4096, 17: 1024}
MAX_HELD = 16 << 20
MAX_START = 16384
NAME_WAIT = 2.0
CONNECT_WAIT = 20.0
HOLD_WAIT = 30.0
ANSWER_WAIT = 60.0
RESTART_AGE = 30
SHORTEST_LIFE = 5.0
LINE_RATE = 200
LINE_BURST = 10000
SO_RCVBUFFORCE = 33
TIME_WAIT, CLOSED = 7, 8
ASSURED = 4
FIN, SYN, RST, ACK = 1, 2, 4, 16
METHODS = (b"GET ", b"HEAD ", b"POST ", b"PUT ", b"DELETE ", b"OPTIONS ", b"PATCH ")
PLAIN = frozenset(b"abcdefghijklmnopqrstuvwxyz0123456789.-_")


def clean(name):
    name = name.lower()[:253]
    return "".join(chr(c) if c in PLAIN else "%%%02X" % c for c in name) or "-"


def tls_name(data):
    hello = b""
    while data:
        if data[0] != 22:
            return b""
        if len(data) < 5:
            return None
        size = struct.unpack("!H", data[3:5])[0]
        if size == 0:
            return b""
        hello += data[5:5 + size]
        if len(hello) >= 4:
            if hello[0] != 1:
                return b""
            if len(hello) >= 4 + int.from_bytes(hello[1:4], "big"):
                break
        if len(data) < 5 + size:
            return None
        data = data[5 + size:]
    else:
        return None
    hello = hello[:4 + int.from_bytes(hello[1:4], "big")]
    at = 4 + 2 + 32
    at += 1 + hello[at]
    at += 2 + struct.unpack("!H", hello[at:at + 2])[0]
    at += 1 + hello[at]
    end = at + 2 + struct.unpack("!H", hello[at:at + 2])[0]
    at += 2
    while at + 4 <= min(end, len(hello)):
        kind, size = struct.unpack("!HH", hello[at:at + 4])
        if kind == 0:
            body = hello[at + 4:at + 4 + size]
            length = struct.unpack("!H", body[3:5])[0]
            return body[5:5 + length] if body[2] == 0 else b""
        at += 4 + size
    return b""


def http_name(data):
    head, done, _ = data.partition(b"\r\n\r\n")
    lines = head.split(b"\r\n")
    for line in lines[1:] if done else lines[1:-1]:
        key, _, value = line.partition(b":")
        if key.lower() == b"host":
            return value.strip().split(b":")[0]
    return b"" if done else None


def find_name(data):
    if not data:
        return None
    try:
        if data[0] == 22:
            return tls_name(data)
        if data.startswith(METHODS):
            return http_name(data)
    except (IndexError, struct.error):
        return b""
    if any(m.startswith(data[:8]) for m in METHODS):
        return None
    return b""


class Flow:
    def __init__(self, now, proto, address, port, seq):
        self.began, self.proto, self.address, self.port, self.seq = now, proto, address, port, seq
        self.parts = {}
        self.name = None
        self.opened = self.acked = self.ending = self.failed = False
        self.heard = None


class Watcher:
    def __init__(self, write):
        self.write = write
        self.flows = {6: {}, 17: {}}
        self.held = 0
        self.budget = LINE_BURST
        self.lost_at = None

    def lost(self, now):
        if self.lost_at is None:
            self.lost_at = now

    def log(self, event, key, flow, sent=0, received=0):
        if self.budget < 1:
            self.lost(flow.began)
            return
        self.budget -= 1
        self.write("bubble-seen %.3f %s %s:%d %s %s %s %d %d %d" % (
            flow.began, event, key[0], key[1], flow.proto, clean(flow.name or b""), flow.address, flow.port, sent, received))

    def open(self, key, flow):
        if not flow.opened:
            flow.opened = True
            self.log("open", key, flow)

    def fail(self, key, flow):
        if not flow.failed:
            flow.failed = True
            self.log("fail", key, flow)

    def settle(self, flow, name):
        self.held -= sum(map(len, flow.parts.values()))
        flow.parts = {}
        flow.name = name

    def drop(self, key):
        flow = self.flows[key[4]].pop(key)
        self.settle(flow, flow.name)
        return flow

    def evict(self, now, key):
        flow = self.drop(key)
        if not flow.failed:
            self.open(key, flow)
        self.lost(now)

    def collect(self, flow, seq, payload):
        at = (seq - flow.seq - 1) & 0xFFFFFFFF
        if flow.name is not None or not payload or at >= MAX_START or at in flow.parts:
            return
        if self.held + len(payload) > MAX_HELD:
            self.settle(flow, b"")
            return
        self.held += len(payload)
        flow.parts[at] = payload
        data = b""
        for start in sorted(flow.parts):
            if start > len(data):
                break
            data += flow.parts[start][len(data) - start:]
        name = find_name(data)
        if name is None and len(data) >= MAX_START:
            name = b""
        if name is not None:
            self.settle(flow, name)

    def packet(self, now, data):
        if len(data) < 20 or data[0] >> 4 != 4:
            return
        header = (data[0] & 15) * 4
        total = struct.unpack("!H", data[2:4])[0]
        body = data[header:total] if total else data[header:]
        if struct.unpack("!H", data[6:8])[0] & 0x1FFF or len(body) < 8:
            return
        source, address = socket.inet_ntoa(data[12:16]), socket.inet_ntoa(data[16:20])
        sport, dport = struct.unpack("!HH", body[:4])
        key = (source, sport, address, dport, data[9])
        if data[9] == 17:
            if key not in self.flows[17]:
                self.start(now, key, Flow(now, "udp", address, dport, 0))
                self.open(key, self.flows[17][key])
        elif data[9] == 6 and len(body) >= 20:
            self.tcp(now, key, body)

    def start(self, now, key, flow):
        flows = self.flows[key[4]]
        if len(flows) >= MAX_FLOWS[key[4]]:
            self.evict(now, next(iter(flows)))
        flows[key] = flow

    def tcp(self, now, key, body):
        seq = struct.unpack("!I", body[4:8])[0]
        offset, flags = (body[12] >> 4) * 4, body[13]
        flow = self.flows[6].get(key)
        if flags & SYN:
            if flags & ACK:
                return
            if flow is None or flow.seq != seq:
                if flow is not None:
                    self.evict(now, key)
                self.start(now, key, Flow(now, "tcp", key[2], key[3], seq))
            return
        if flow is None or offset < 20:
            return
        if flags & ACK:
            flow.acked = True
        self.collect(flow, seq, body[offset:])
        if flags & (FIN | RST):
            flow.ending = True
        if flow.name is not None or flow.ending:
            self.open(key, flow)

    def counted(self, now, destroyed, key, state, assured, sent, received):
        flow = self.flows.get(key[4], {}).get(key)
        if flow is None:
            return
        if destroyed:
            if now - flow.began < SHORTEST_LIFE:
                return
            flow.acked = flow.acked or assured
        else:
            flow.heard = now
            if assured:
                flow.acked = True
                self.open(key, flow)
            if not flow.ending or state not in (TIME_WAIT, CLOSED):
                return
        self.drop(key)
        if key[4] == 6 and not flow.acked:
            self.fail(key, flow)
        elif sent is not None and received is not None:
            self.log("end", key, flow, sent, received)
        else:
            self.open(key, flow)

    def sweep(self, now, seconds=1.0):
        self.budget = min(LINE_BURST, self.budget + LINE_RATE * seconds)
        if self.lost_at is not None:
            self.write("bubble-seen lost %.3f" % self.lost_at)
            self.lost_at = None
        asked = []
        for key, flow in list(self.flows[6].items()):
            age = now - flow.began
            if not flow.acked and age > CONNECT_WAIT:
                self.fail(key, flow)
            if flow.acked and age > NAME_WAIT:
                self.open(key, flow)
            if age > HOLD_WAIT and flow.name is None:
                self.settle(flow, b"")
            if flow.ending or flow.failed and not flow.acked:
                if flow.heard is None:
                    flow.heard = now
                if now - flow.heard > ANSWER_WAIT:
                    self.drop(key)
                else:
                    asked.append(key)
        return asked


def attribute(kind, value):
    size = 4 + len(value)
    return struct.pack("=HH", size, kind) + value + b"\0" * (-size % 4)


def attributes(data):
    at = 0
    while at + 4 <= len(data):
        size, kind = struct.unpack("=HH", data[at:at + 4])
        if size < 4:
            return
        yield kind & 0x3FFF, data[at + 4:at + size]
        at += size + 3 & ~3


def messages(data):
    at = 0
    while at + 16 <= len(data):
        size, kind = struct.unpack("=IH", data[at:at + 6])
        if size < 16:
            return
        yield kind, data[at + 20:at + size]
        at += size + 3 & ~3


def packets(data):
    for kind, body in messages(data):
        if kind == 4 << 8:
            for name, value in attributes(body):
                if name == 9:
                    yield value


def question(key):
    source, sport, address, dport, proto = key
    ip = attribute(1, socket.inet_aton(source)) + attribute(2, socket.inet_aton(address))
    ports = attribute(1, bytes([proto])) + attribute(2, struct.pack("!H", sport)) + attribute(3, struct.pack("!H", dport))
    body = struct.pack("!BBH", 2, 0, 0) + attribute(0x8001, attribute(0x8001, ip) + attribute(0x8002, ports))
    return struct.pack("=IHHII", 16 + len(body), 1 << 8 | 1, 1, 0, 0) + body


def counters(data):
    for kind, body in messages(data):
        if kind not in (1 << 8, 1 << 8 | 2):
            continue
        try:
            fields = dict(attributes(body))
            tuple_ = dict(attributes(fields[1]))
            ip, ports = dict(attributes(tuple_[1])), dict(attributes(tuple_[2]))
            key = (socket.inet_ntoa(ip[1]), struct.unpack("!H", ports[2])[0],
                   socket.inet_ntoa(ip[2]), struct.unpack("!H", ports[3])[0], ports[1][0])
            state = dict(attributes(dict(attributes(fields.get(4, b""))).get(1, b""))).get(1, b"\0")[0]
            assured = struct.unpack("!I", fields.get(3, bytes(4)))[0] & ASSURED != 0
            sizes = [dict(attributes(fields.get(n, b""))).get(2) for n in (9, 10)]
            sent, received = [None if s is None else struct.unpack("!Q", s)[0] for s in sizes]
        except (KeyError, IndexError, OSError, struct.error):
            continue
        yield kind == 1 << 8 | 2, key, state, assured, sent, received


def configure(sock, group, settings):
    body = struct.pack("!BBH", 0, 0, group) + settings
    sock.send(struct.pack("=IHHII", 16 + len(body), 4 << 8 | 1, 1 | 4, 1, 0) + body)
    reply = sock.recv(65536)
    if struct.unpack("=H", reply[4:6])[0] == 2:
        code = -struct.unpack("=i", reply[16:20])[0]
        if code:
            raise OSError(code, os.strerror(code))


def netlink(groups):
    sock = socket.socket(socket.AF_NETLINK, socket.SOCK_RAW, 12)
    sock.setsockopt(socket.SOL_SOCKET, SO_RCVBUFFORCE, 8 << 20)
    sock.bind((0, groups))
    return sock


def receive(sock):
    try:
        return sock.recv(1 << 18)
    except BlockingIOError:
        return b""
    except OSError as e:
        if e.errno != errno.ENOBUFS:
            raise
        return None


def main(group, launched):
    seen, tracked = netlink(0), netlink(1 << 2)
    configure(seen, group, attribute(1, b"\1"))
    configure(seen, group, attribute(2, struct.pack("!IBB", 4096, 2, 0)) + attribute(4, struct.pack("!I", 1)) + attribute(5, struct.pack("!I", 1)))
    seen.setblocking(False)
    tracked.setblocking(False)
    with socket.socket(socket.AF_UNIX, socket.SOCK_DGRAM) as ready:
        ready.sendto(b"READY=1", os.environ["NOTIFY_SOCKET"].replace("@", "\0", 1))
    watcher = Watcher(lambda line: print(line, flush=True))
    if time.time() - launched > RESTART_AGE:
        watcher.lost(time.time())
    swept = time.monotonic()
    while True:
        readable = select.select([seen, tracked], [], [], 1)[0]
        now = time.time()
        if seen in readable:
            data = receive(seen)
            if data is None:
                watcher.lost(now)
            for packet in packets(data or b""):
                watcher.packet(now, packet)
        if tracked in readable:
            for answer in counters(receive(tracked) or b""):
                watcher.counted(now, *answer)
        elapsed = time.monotonic() - swept
        if elapsed >= 1:
            swept += elapsed
            for key in watcher.sweep(now, elapsed):
                try:
                    tracked.send(question(key))
                except OSError:
                    break


if __name__ == "__main__":
    main(int(sys.argv[1]), int(sys.argv[2]))
