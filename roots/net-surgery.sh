#!/bin/sh
# net-surgery — move the motherhurd's pfinet onto an eth-multiplexer veth.
#
# Inter-hurd traffic (motherhurd <-> subhurd cells) only flows when every pfinet
# sits behind the eth-multiplexer: a pfinet holding the raw NIC's read filter
# starves the mux, so the motherhurd's pfinet gets veth0 and cells get veth1+
# (boot -f). Run DETACHED (setsid nohup): it kills networking mid-flight, so the
# launching ssh session dies; the caller polls for recovery.
#
# Idempotence is the caller's job (skip when a pfinet already uses /dev/eth-mux/).
# The static address is the deterministic first slirp DHCP lease (10.0.2.15),
# which the ssh hostfwd targets.
set -e
pkill -9 -f "^/hurd/pfinet" || true
sleep 1
settrans -g -f /servers/socket/2 2>/dev/null || true
settrans -g -f /servers/socket/26 2>/dev/null || true
sleep 1
fsysopts /dev/eth-mux >/dev/null 2>&1 || {
  mkdir -p /dev/eth-mux
  settrans -c /dev/eth-mux /hurd/eth-multiplexer --interface=/dev/vnet0 \
    >/dev/null 2>&1 </dev/null
}
ls /dev/eth-mux/veth0 >/dev/null 2>&1 || true   # materialize the lazy node
settrans -c /servers/socket/2 /hurd/pfinet -i /dev/eth-mux/veth0 \
  -a 10.0.2.15 -g 10.0.2.2 -m 255.255.255.0 >/dev/null 2>&1 </dev/null
echo done > /root/net-surgery.done
