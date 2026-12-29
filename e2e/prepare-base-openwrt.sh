#!/bin/bash
# Creates ~/.cache/magitrickle-e2e/openwrt-base.img: the stock OpenWrt x86_64 image with a bigger root file system,
# a root password and the tools and kernel modules the tests need. Boots the VM with internet access once to run opkg.
# Needs: qemu-system-x86_64 with KVM, socat, sshpass, curl.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
cache=${E2E_CACHE:-$HOME/.cache/magitrickle-e2e}
ver=${OPENWRT_VERSION:-24.10.5}
out=${E2E_OPENWRT_BASE:-$cache/openwrt-base.img}
name=openwrt-$ver-x86-64-generic-ext4-combined.img.gz
url=https://downloads.openwrt.org/releases/$ver/targets/x86/64
mkdir -p "$cache"

if [ ! -f "$cache/$name" ]; then
	curl -fsSL -o "$cache/$name.part" "$url/$name"
	curl -fsSL "$url/sha256sums" | grep " \*$name\$" | (cd "$cache" && sed "s/\*$name/*$name.part/" | sha256sum -c -)
	mv "$cache/$name.part" "$cache/$name"
fi
# gzip warns about the padding after the image
gunzip -c "$cache/$name" >"$out" 2>/dev/null || [ -s "$out" ]
truncate -s 1G "$out"

export E2E_OPENWRT_BASE=$out E2E_WAN=user
"$here/emulator-openwrt.sh" start
T=${E2E_TMP:-/dev/shm/router-e2e-openwrt}
ssh() {
	SSHPASS=openwrt sshpass -e ssh -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR -p 8022 root@127.0.0.1 "$@"
}
# No root password in the stock image and dropbear refuses empty ones: set it through the serial console.
(printf '\r'; sleep 1; printf '(echo openwrt; echo openwrt) | passwd root\r'; sleep 2) |
	socat -T3 - UNIX-CONNECT:"$T/console.sock" >/dev/null
for _ in $(seq 20); do ssh true 2>/dev/null && break; sleep 1; done

# Wait for the WAN lease: opkg needs the internet.
ssh 'for i in $(seq 30); do ping -c1 -W1 downloads.openwrt.org >/dev/null 2>&1 && break; sleep 1; done; opkg update'
# The stock partition is ~100 MiB; grow it to the image size (ext4 grows online).
ssh 'opkg install parted resize2fs && parted -s /dev/vda resizepart 2 100% && resize2fs /dev/vda2' || true
# tcpdump, bind-dig, curl, socat, conntrack: used by the tests; ip-full and kmod-veth: veth pairs and ip rule options;
# kmod-dummy: stands in for a VPN interface; the rest is what the magitrickle package depends on, plus NFQUEUE.
ssh 'opkg install ip-full ipset iptables-nft ip6tables-nft iptables-mod-conntrack-extra iptables-mod-ipopt iptables-mod-nfqueue \
	kmod-ipt-nat kmod-ipt-ipset kmod-nft-queue kmod-veth kmod-dummy conntrack curl ca-bundle tcpdump bind-dig socat \
	coreutils-base64 && sync'
# The VM works on a copy in tmpfs: wait for a clean shutdown, then keep the copy as the base image.
ssh 'poweroff' || true
for _ in $(seq 30); do pgrep -f "$T/disk.img" >/dev/null || break; sleep 1; done
cp --sparse=always "$T/disk.img" "$out"
"$here/emulator-openwrt.sh" stop
echo "base image: $out"
