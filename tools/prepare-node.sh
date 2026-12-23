#!/bin/sh
# Run on a drained Linux worker as root with an already built runtime.
set -eu
lib=${1:?pass the path to build/libvgpu.so}
cuda=${CUDA_HOME:-/usr/local/cuda}
root=/var/lib/dynfas
test -s "$lib"
tmp=$(mktemp -d)
trap 'rm -f "$tmp/inventory" "$tmp/inventory.json"; rmdir "$tmp"' EXIT
cc -O2 -I"$cuda/include" "$(dirname "$0")/inventory.c" -lcuda -o "$tmp/inventory"
"$tmp/inventory" > "$tmp/inventory.json"
cat "$tmp/inventory.json"
# Refuse a GPU that cannot be resolved by the runtime's NVIDIA CDI driver.
devices=$(nvidia-ctk cdi list)
for id in $(grep -o 'GPU-[0-9a-f-]*' "$tmp/inventory.json"); do
    echo "$devices" | grep -Fx "nvidia.com/gpu=$id" >/dev/null || {
        echo "Missing NVIDIA CDI UUID entry for $id" >&2
        exit 1
    }
done
install -d -m 0755 "$root"
if [ ! -d "$root/ledger" ]; then install -d -m 0770 "$root/ledger"; fi
if [ -e "$root/libvgpu.so" ] && ! cmp -s "$lib" "$root/libvgpu.so"; then
    echo "Existing runtime differs. Drain workloads and version the old library first." >&2
    exit 1
fi
if [ ! -e "$root/libvgpu.so" ]; then install -m 0555 "$lib" "$root/libvgpu.so"; fi
install -m 0644 "$tmp/inventory.json" "$root/inventory.json"
