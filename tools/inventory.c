// Build on the target Linux GPU host using the same toolkit as HAMi-core.
#include <cuda.h>
#include <stdio.h>
#include <stdlib.h>
#define CHECK(call) do { CUresult err = (call); if (err != CUDA_SUCCESS) { \
  fprintf(stderr, "%s: CUDA error %d\n", #call, err); return 1; } } while(0)

int main(void) {
    int count;
    CHECK(cuInit(0));
    CHECK(cuDeviceGetCount(&count));
    if (!count) return 1;
    puts("[");
    for (int i = 0; i < count; i++) {
        CUdevice dev;
        CUuuid id;
        CUdevResource all = {0}, rest = {0};
        size_t bytes;
        CHECK(cuDeviceGet(&dev, i));
        CHECK(cuDeviceGetUuid(&id, dev));
        CHECK(cuDeviceTotalMem(&bytes, dev));
        CHECK(cuDeviceGetDevResource(dev, &all, CU_DEV_RESOURCE_TYPE_SM));
        unsigned total = all.sm.smCount, n = total;
        CUdevResource *parts = calloc(n, sizeof(*parts));
        if (!parts || !n || bytes/(1<<20) <= 1024) return 1;
        CHECK(cuDevSmResourceSplitByCount(parts, &n, &all, &rest, 0, 1));
        if (!n || n > total || !parts[0].sm.smCount) return 1;
        unsigned grain = parts[0].sm.smCount;
        for (unsigned j = 0; j < n; j++)
            if (parts[j].sm.smCount != grain) return 1;
        free(parts);
        printf("%s{\"UUID\":\"GPU-", i ? ",\n" : "");
        for (int j = 0; j < 16; j++) {
            if (j==4 || j==6 || j==8 || j==10) putchar('-');
            printf("%02x", (unsigned char)id.bytes[j]);
        }
        // Keep 1 GiB for driver and context overhead; adjust after profiling.
        printf("\",\"SM\":%u,\"Grain\":%u,\"Groups\":%u,\"MemoryMiB\":%zu}",
               total, grain, n, bytes/(1<<20)-1024);
    }
    puts("\n]");
    return 0;
}
