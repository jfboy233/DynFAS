# syntax=docker/dockerfile:1
# Build using the pinned HAMi-core-greencontext repository as build context.
FROM ubuntu:24.04
COPY build/test/green_partition_probe /probe
COPY <<'SCRIPT' /run-probes.sh
#!/bin/sh
set -eu
mkdir -p /tmp/vgpulock
echo "GPU=$DYNFAS_GPU_UUID CLAIM=$DYNFAS_CLAIM_UID SHARE=$HAMI_GREEN_ALLOCATION_ID EXPECTED=$HAMI_GREEN_EXPECTED_SMS"
case "$PROBE_WORKERS" in
    1|2) ;;
    *) exit 2 ;;
esac
# Separate input pipes let both workers hold their leases during inspection.
i=1
pids=""
while [ "$i" -le "$PROBE_WORKERS" ]; do
    (sleep 60; echo go) | /probe &
    pids="$pids $!"
    i=$((i+1))
done
status=0
for pid in $pids; do
    wait "$pid" || status=1
done
exit "$status"
SCRIPT
ENV PROBE_WORKERS=1
CMD ["/bin/sh", "/run-probes.sh"]
