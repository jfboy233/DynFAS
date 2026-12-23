# DynFAS · Kubernetes DRA + CUDA Green Context

本版实现论文算法 1（Allocation Policy）和双窗口拟合、漂移检测，用于可信 Linux 实验集群的 GPU 共享原型。一个 Pod 申请一张卡上的 SM 百分比和显存 MiB。DynFAS 按碎片概率选择节点和 GPU，kube-scheduler 通过同一份 ResourceClaim 分配两个维度，kubelet 调用节点驱动，通过 CDI 注入 [HAMi-core-greencontext](https://github.com/jfboy233/HAMi-core-greencontext/tree/265ce802a7e8251597024a2c5a429586095b3022) 的 libvgpu.so。

```text
带 schedulingGate 的 Pod
  → dynfas-planner 计算 ΔP，创建指定 UUID 的 Claim，移除 gate
  → kube-scheduler 校验节点和 DRA 容量，分配 shareID，绑定 Pod
  → dynfas-node 校验分配结果，返回 NVIDIA GPU 和 DynFAS 两个 CDI ID
  → 容器进程首次创建非阻塞 Stream 时尝试领取 SM
```

[算法、SM Ledger 冲突与后续方案](coordination.md) · [调度代码](../cmd/dynfas/planner.go) · [节点驱动](../cmd/dynfas/node.go) · [示例](../examples/probes.yaml)

## 1. 环境检查

- 推荐 Kubernetes 1.36，使用 resource.k8s.io/v1 和 **DRAConsumableCapacity**。该特性在 [1.36 默认开启](https://v1-36.docs.kubernetes.io/docs/reference/command-line-tools-reference/feature-gates/)。检查控制面和 kubelet 版本及门控。沿用 default-scheduler，保持 DynamicResources 插件开启。传统 nvidia.com/gpu 扩展资源与本驱动之间没有自动互斥。
- 只在空闲测试节点启用。排除同卡上其他 Device Plugin、DRA 驱动、整卡作业、MPS、MIG 和绕过 DynFAS 的进程。使用全局唯一的物理 GPU UUID。首次测试仅发布一张 GPU。
- Linux、glibc、NVIDIA 驱动和支持 Green Context Stream API 的 CUDA Toolkit。目标机需要 cc、libcuda、CMake、nvcc 及 HAMi-core 的构建依赖。确认容器运行时启用了 CDI，识别 /var/run/cdi 以及 NVIDIA 的 CDI 目录。用 [NVIDIA CDI 工具](https://docs.nvidia.com/datacenter/cloud-native/container-toolkit/latest/cdi-support.html) 确认有 nvidia.com/gpu=GPU-... 的 UUID 条目。只有索引名时先配置 UUID 命名。
- Helm 3、可访问的镜像仓库和允许 hostPath 的实验命名空间。每集群安装一个 release。节点插件有权写 kubelet 插件目录及 CDI 配置，调度控制器读全集群的节点、Pod、Claim 和 Slice，只处理安装命名空间的请求。仅允许可信用户创建这些 Pod 和 Claim。

## 算法 1 的输入分布 D

在 [values.yaml](../charts/dynfas/values.yaml) 中设置 demandProfile。每行依次为 CPU 毫核、主存字节、SM 百分比、显存 MiB。默认三行是便于跑通原型的合成样本。实际实验请通过 Helm 的 -f 传入自己的历史需求样本，重复行会增加该需求的权重。运行时以该分布初始化长期窗口，短窗口使用最近 shortWindow 个新请求（默认 64），按式 8 融合。相似度不高于 driftThreshold（默认 0.8）时更新对应维度的长期分布。查看日志中的 alpha、drift，维度依次为 CPU、主存、SM 和显存。算法按真实需求过滤候选并选择节点碎片概率增量最小的节点和 GPU。

## 2. 准备节点和镜像

以下命令从 DynFAS 仓库根目录执行。使用仓库固定的 Core 子模块版本。节点脚本仅在已排空的目标节点执行，安装一次后无需在应用镜像中打包 libvgpu.so。

```bash
git submodule update --init HAMi-core-greencontext
export CORE="$PWD/HAMi-core-greencontext"
export CUDA_HOME=/usr/local/cuda
(cd "$CORE" && sh build.sh)
# 单独链接探针，避免引入不需要的测试依赖
mkdir -p "$CORE/build/test"
cc -I"$CUDA_HOME/include" "$CORE/test/green_partition_probe.c" -lcuda \
  -o "$CORE/build/test/green_partition_probe"
sudo env CUDA_HOME="$CUDA_HOME" sh tools/prepare-node.sh "$CORE/build/libvgpu.so"
cat /var/lib/dynfas/inventory.json
```

脚本用 CUDA 查询 SM 总数、最小分组和显存，默认每卡预留 1024 MiB。可以在启动前从 JSON 数组中移除不参与实验的卡，或降低 MemoryMiB。脚本同时创建共享 ledger 目录。更新库存后重启节点 DaemonSet。升级库前先排空节点，避免替换活跃库或账本 inode。默认实验容器使用 root，其他 UID 需要为账本文件和目录配置共同的读写权限。

```bash
export REGISTRY=registry.example.com/my-lab
export NODE=gpu-worker-1
docker build -t "$REGISTRY/dynfas:0.1.1" .
docker build -f examples/Dockerfile -t "$REGISTRY/dynfas-probe:0.1.1" "$CORE"
docker push "$REGISTRY/dynfas:0.1.1"
docker push "$REGISTRY/dynfas-probe:0.1.1"
kubectl label node "$NODE" gpu.dynfas.io/enabled=true --overwrite
helm upgrade --install dynfas charts/dynfas -n dynfas --create-namespace \
  --set-string image="$REGISTRY/dynfas:0.1.1"
kubectl -n dynfas rollout status ds/dynfas-node
kubectl -n dynfas rollout status deploy/dynfas-planner
kubectl get deviceclass dynfas-gpu
kubectl get resourceslices -o yaml
```

镜像由使用者构建。自定义 kubelet 路径用 --set kubeletRoot=/实际路径，带污点的节点配置 values.yaml 中的 tolerations。确认 Slice 的 spec.driver 是 gpu.dynfas.io，nodeName 与节点一致，设备有 allowMultipleAllocations 和两项 capacity。

### 升级与默认流

0.1.1 需要重新构建驱动和探针镜像，并在每台实验节点更新实际挂载的 libvgpu.so。Helm 不会更新宿主机动态库。先排空旧版工作负载并确认已释放锁，备份并移走旧库，再运行上面的准备脚本。脚本遇到内容不同的已安装库会拒绝覆盖。保留原 ledger 目录和文件，避免运行时混用新旧版本。重建测试 Pod，让 kubelet 重新执行 Prepare。

默认使用显式非阻塞流。给安装命令加 `--set greenDefaultStream=true` 可以测试实验性的默认流桥接。驱动向新准备的容器传入 `HAMI_GREEN_DEFAULT_STREAM=1`。桥接仅覆盖已拦截的 Kernel 提交，会增加事件和流操作开销。跨线程提交顺序、CUDA Graph 和框架兼容性需要独立验证。

## 3. 运行两个 Pod

```bash
sed "s|image: dynfas-probe:|image: $REGISTRY/dynfas-probe:|g" examples/probes.yaml \
  | kubectl -n dynfas apply -f -
kubectl -n dynfas get pods,resourceclaims -o wide
kubectl -n dynfas get resourceclaim dynfas-probe-a -o yaml
kubectl -n dynfas logs deploy/dynfas-planner
kubectl -n dynfas logs ds/dynfas-node
```

两份请求分别为 30% 和 50%，各 2048 MiB。新任务复制示例时保持 claim 名为 dynfas-加 Pod 名，容器也要引用它。用 gpu.dynfas.io/sm 和 gpu.dynfas.io/memory-mib 两个注解，无需手填 LD_PRELOAD 或 schedulerName。保留 schedulingGates 中的 gpu.dynfas.io/plan。DynFAS 直接按真实请求模拟放置。

probe-a 的两个进程共享一份 30% 配额，probe-b 的单进程申请 50%。每个进程有约 60 秒的等待时间。首次拉镜像过慢时先预热。三个 READY 都出现时，在 GPU 宿主机运行以下命令，确认三个进程同时持锁。两个 A 进程的 claim、share 和 smids 应相同，B 的 share 应不同，SM 集合应无交集。观察时应排除 admitting 为 true 的暂态记录。

```bash
sudo python3 tools/ledger.py
```

探针结束后，在有该节点 inventory.json 副本的机器执行以下命令。

```bash
kubectl -n dynfas logs probe-a > a.log
kubectl -n dynfas logs probe-b > b.log
python3 examples/check.py /var/lib/dynfas/inventory.json a.log b.log
```

例如 132 SM、粒度 8 时，两个 A 进程都应看到同一组 32 个 SM，B 应看到另外 64 个 SM。只比较日志无法证明并发时段或硬件级排他性。多卡测试时算法可能选择不同卡。

## 4. 故障定位与清理

| 现象 | 优先检查 |
|---|---|
| SchedulingGated | 查看 planner 日志，确认命名空间、标签、粒度、资源需求和 Claim 名 |
| Pending | kubectl describe pod，检查节点亲和性、污点、PVC 和指定 UUID 的剩余容量。选定 GPU 后尚无自动改选 |
| ContainerCreating | 查看 kubelet 日志、ResourceClaim.status.allocation.devices.results 的 shareID 和 consumedCapacity、NVIDIA CDI UUID 与 /var/run/cdi/dynfas-*.json |
| CUDA 初始化失败 | 检查库的 glibc 依赖、驱动 API、显式非阻塞 Stream、账本目录、运行库错误日志和 tools/ledger.py |

先删除实验 Pod，等 kubelet 完成 Unprepare 和 Claim 回收，再卸载驱动。保留已结束 Pod 时，对应具名 Claim 也可能继续占用配额。

```bash
kubectl -n dynfas delete pod probe-a probe-b --ignore-not-found
kubectl -n dynfas get resourceclaims
helm uninstall dynfas -n dynfas
kubectl label node "$NODE" gpu.dynfas.io/enabled-
kubectl get resourceslices --field-selector spec.driver=gpu.dynfas.io
```

Slice 由节点驱动动态发布，卸载 Helm 后如有遗留，确认无活跃 Claim 后按名称清理。节点上的运行库和账本目录保留。

## 开发验证

```bash
go test -count=1 ./...
go vet ./...
python3 -B -m unittest tools.test_ledger examples.test_check
CGO_ENABLED=0 GOOS=linux go build -o dynfas ./cmd/dynfas
helm lint charts/dynfas --kube-version 1.36.1
helm template dynfas charts/dynfas --kube-version 1.36.1 -n dynfas
```

测试含 Kubernetes 官方 structured allocator 的 CEL 和容量分配、模拟客户端调度重启、CDI 准备与释放、论文公式和粒度边界。实际安装、驱动探测、GPU 并发、显存上限及应用兼容性仍需在目标集群验证。
