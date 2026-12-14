#!/bin/bash
# Starts/stops a disposable OpenWrt x86_64 VM (QEMU + KVM) in tmpfs.
# Usage: emulator-openwrt.sh start|stop|status
# Env: E2E_OPENWRT_BASE (disk image, see prepare-base-openwrt.sh), E2E_TMP (work dir in tmpfs),
#      E2E_WAN (offline by default; "user" gives the VM internet access), E2E_MEM (MiB), E2E_FORWARDS
set -eu
BASE=${E2E_OPENWRT_BASE:-$HOME/.cache/magitrickle-e2e/openwrt-base.img}
T=${E2E_TMP:-/dev/shm/router-e2e-openwrt}
MEM=${E2E_MEM:-512}
# host:guest pairs on the LAN address; 8022 is SSH, 8081 the MagiTrickle API, 8053 DNS (UDP and TCP)
FORWARDS=${E2E_FORWARDS:-8022:22;8081:8080;8053:53}

stop() {
	if [ -S "$T/monitor.sock" ]; then
		echo quit | socat - UNIX-CONNECT:"$T/monitor.sock" >/dev/null 2>&1 || true
		sleep 1
	fi
	rm -rf "$T"
}

case "${1:-}" in
start)
	stop
	mkdir -p "$T"
	cp --sparse=always "$BASE" "$T/disk.img"
	lan="user,id=lan,net=192.168.1.0/24,host=192.168.1.2,restrict=off"
	IFS=';' read -ra fw <<<"$FORWARDS"
	for f in "${fw[@]}"; do
		lan+=",hostfwd=tcp:127.0.0.1:${f%%:*}-192.168.1.1:${f##*:}"
	done
	# UDP DNS from the LAN "PC": the packets cross PREROUTING like those of a real client.
	lan+=",hostfwd=udp:127.0.0.1:8053-192.168.1.1:53"
	wan="user,id=wan,net=10.0.2.0/24"
	[ "${E2E_WAN:-offline}" = offline ] && wan+=",restrict=on"
	(setsid qemu-system-x86_64 -machine q35,accel=kvm -cpu host -smp 2 -m "$MEM" \
		-display none -monitor unix:"$T/monitor.sock",server,nowait \
		-serial unix:"$T/console.sock",server,nowait \
		-drive file="$T/disk.img",format=raw,if=virtio \
		-netdev "$lan" -device virtio-net-pci,netdev=lan,mac=52:54:00:12:01:01 \
		-netdev "$wan" -device virtio-net-pci,netdev=wan,mac=52:54:00:12:02:01 \
		>"$T/run.log" 2>&1 &)
	for _ in $(seq 60); do
		(echo | socat -T2 - TCP:127.0.0.1:8022,connect-timeout=2 | grep -q SSH) 2>/dev/null && exit 0
		sleep 2
	done
	echo "router did not come up" >&2
	exit 1
	;;
stop) stop ;;
status) (echo | socat -T2 - TCP:127.0.0.1:8022,connect-timeout=2 | grep -q SSH) 2>/dev/null && echo up || echo down ;;
*) echo "usage: $0 start|stop|status" >&2; exit 2 ;;
esac
