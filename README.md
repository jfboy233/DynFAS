# DynFAS

DynFAS schedules GPU workloads on Kubernetes to reduce resource fragmentation. It uses Kubernetes DRA to allocate GPU compute and memory on the same device and [HAMi-core-greencontext](https://github.com/jfboy233/HAMi-core-greencontext) to partition SMs with CUDA Green Contexts.
