#!/usr/bin/env python3
"""bootcell — run `boot` for one sandbox on a pty, relaying console output to a log.

boot requires a tty on fd 0 (init_termstate) but must run detached from any ssh
session, so this daemon owns the pty itself. Console input is not serviced (see
ancillary issue #13: late pty input is not delivered); sandboxes are driven over
sshd instead. Console output is the forensic channel.

usage: bootcell.py NAME STORE [ip=... gw=... share=... proxy=... agent=...]
"""
import os
import pty
import sys
import time

name, store = sys.argv[1], sys.argv[2]
cmdline = " ".join(["root=pseudo-root"] + sys.argv[3:])
# Logs and pid files always live in the state fs, whatever the store (a store
# file or a raw partition like /dev/wd1s2, whose dirname is meaningless).
base = "/aux/hurdbox"

log = open(os.path.join(base, "cell-%s.boot.log" % name), "ab", buffering=0)
log.write(("\n=== bootcell %s %s ===\n" % (time.strftime("%Y-%m-%dT%H:%M:%S"), cmdline)).encode())

pid, master = pty.fork()
if pid == 0:
    os.chdir(base)
    os.execv("/usr/bin/boot",
             ["boot", "-f", "eth0=/dev/eth-mux/veth1", "-v", "-v",
              "--boot-script", os.path.join(base, "servers.boot"),
              "-c", cmdline,
              "-D", "/", store])

with open(os.path.join(base, "cell-%s.bootpid" % name), "w") as f:
    f.write(str(pid))

while True:
    try:
        data = os.read(master, 4096)
    except OSError:
        break
    if not data:
        break
    log.write(data)
