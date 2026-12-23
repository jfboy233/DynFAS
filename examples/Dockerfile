# Build using the HAMi-core-greencontext repository as build context.
FROM ubuntu:24.04
COPY build/test/green_partition_probe /probe
# Hold stdin open after READY so both probes can keep their locks concurrently.
CMD ["/bin/sh", "-ec", "mkdir -p /tmp/vgpulock; echo GPU=$DYNFAS_GPU_UUID CLAIM=$DYNFAS_CLAIM_UID; (sleep 60; echo go) | /probe"]
