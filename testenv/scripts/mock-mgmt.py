#!/usr/bin/env python3
"""模拟支持 webauth 的 OpenVPN 客户端 + OpenVPN 管理接口（协议级）。

auth-oauth2 按 openvpn.addr 连进来（tcp），本脚本：
  1) 收口令行 -> SUCCESS
  2) 应答 version（Management Version 5）
  3) 推送一个 >CLIENT:CONNECT 事件，ENV 带 IV_SSO=webauth、common_name、username
  4) 捕获 client-pending-auth 里的 WEB_AUTH URL 写入 --url-file
  5) 等 client-auth(-nt)（接受）或 client-deny（拒绝），打印结果退出

退出码：0=结果与 --expect 一致；3=不一致；4=超时。
"""
import argparse
import re
import socket
import sys
import time

BANNER = b">INFO:OpenVPN Management Interface Version 5 -- type 'help' for more info\r\n"


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--port", type=int, required=True)
    ap.add_argument("--password-file", required=True)
    ap.add_argument("--cn", required=True, help="CONNECT 事件的 common_name（证书 CN）")
    ap.add_argument("--username", default="user")
    ap.add_argument("--expect", choices=["accept", "deny"], required=True)
    ap.add_argument("--url-file", default="", help="捕获 AUTH_URL 写入路径")
    ap.add_argument("--cid", type=int, default=42)
    ap.add_argument("--kid", type=int, default=1)
    ap.add_argument("--timeout", type=int, default=60)
    a = ap.parse_args()

    password = open(a.password_file).read().strip()
    srv = socket.socket()
    srv.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    srv.bind(("127.0.0.1", a.port))
    srv.listen(1)
    srv.settimeout(a.timeout)
    print(f"mock-mgmt: listening 127.0.0.1:{a.port}", flush=True)
    conn, _ = srv.accept()
    buf = b""
    # auth-oauth2 先探测 15 字节提示符（"ENTER PASSWORD:"），收到后才发口令
    conn.sendall(b"ENTER PASSWORD:")

    def readline_timeout(t):
        nonlocal buf
        conn.settimeout(t)
        while b"\n" not in buf:
            d = conn.recv(4096)
            if not d:
                return None
            buf += d
        line, _, buf = buf.partition(b"\n")
        return line.decode(errors="replace").strip()

    def sendmsg(s):
        conn.sendall(s.encode())

    got = readline_timeout(a.timeout)
    if got != password:
        print("DENY-RESULT: bad mgmt password", flush=True)
        return 4
    sendmsg("SUCCESS: password is correct\r\n")

    cmd = readline_timeout(a.timeout)
    if cmd and cmd.startswith("version"):
        sendmsg("OpenVPN Version: OpenVPN 2.6.23 (mock)\r\n"
                "Management Version: 5\r\n"
                "END\r\n")

    connect = (f">CLIENT:CONNECT,{a.cid},{a.kid}\r\n"
               f">CLIENT:ENV,IV_SSO=webauth\r\n"
               f">CLIENT:ENV,common_name={a.cn}\r\n"
               f">CLIENT:ENV,username={a.username}\r\n"
               f">CLIENT:ENV,password=x\r\n"
               f">CLIENT:ENV,untrusted_ip=127.0.0.1\r\n"
               f">CLIENT:ENV,session_id=mock-session\r\n"
               f">CLIENT:ENV,session_state=Initial\r\n"
               f">CLIENT:ENV,END\r\n")
    sendmsg(connect)

    deadline = time.time() + a.timeout
    while time.time() < deadline:
        try:
            cmd = readline_timeout(deadline - time.time())
        except socket.timeout:
            break
        if cmd is None:
            break
        if cmd.startswith("client-pending-auth"):
            m = re.search(r'WEB_AUTH::(\S+?)"', cmd)
            if m and a.url_file:
                open(a.url_file, "w").write(m.group(1))
                print("mock-mgmt: AUTH_URL captured", flush=True)
            sendmsg(f"SUCCESS: Client ID {a.cid} authentication deferred\r\n")
        elif cmd.startswith("client-auth"):
            if not cmd.startswith("client-auth-nt"):
                # 带消息的 client-auth：继续吞行直到 END（整个消息体算一条命令）
                while cmd is not None and cmd != "END":
                    cmd = readline_timeout(deadline - time.time())
            print(f"mock-mgmt: client-auth(-nt) -> ACCEPT (cid {a.cid})", flush=True)
            sendmsg("SUCCESS: client authorized\r\n")
            return 0 if a.expect == "accept" else 3
        elif cmd.startswith("client-deny"):
            reason = re.sub(r'^client-deny \d+ \d+ "([^"]*)".*$', r"\1", cmd)
            print(f"mock-mgmt: client-deny reason={reason!r} -> DENY", flush=True)
            sendmsg("SUCCESS: client has been denied\r\n")
            return 0 if a.expect == "deny" else 3
        elif cmd:
            sendmsg("SUCCESS: command succeeded\r\n")
    print("mock-mgmt: timed out waiting for decision", flush=True)
    return 4


if __name__ == "__main__":
    sys.exit(main())
