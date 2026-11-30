#!/usr/bin/env bash
# Build a static libpcap without the optional backends (D-Bus, RDMA,
# Bluetooth, USB, libnl): the distribution libpcap is linked against
# libdbus, which breaks the static build of traffic-mirroring.
set -euo pipefail

VERSION=1.11.1
SHA256=7985b1d20ff82c1e384115038046e0b15034648c6f45c92e08601d4ee1b369ed

sudo apt-get update
sudo apt-get install -y flex bison

cd "$(mktemp -d)"
curl -sSfLO "https://www.tcpdump.org/release/libpcap-${VERSION}.tar.gz"
echo "${SHA256}  libpcap-${VERSION}.tar.gz" | sha256sum -c -
tar xzf "libpcap-${VERSION}.tar.gz"
cd "libpcap-${VERSION}"
./configure --disable-shared --disable-dbus --disable-rdma \
  --disable-bluetooth --disable-usb --without-libnl
make -j"$(nproc)"
sudo make install
