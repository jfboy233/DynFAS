# DynFAS 和 Green Context 如何协调

## 两个阶段的承诺

DRA 分配对某张物理卡的容量使用权。节点插件通过 ResourceSlice 发布每张卡的 UUID、总 SM、最小分组、组数、100 个百分比单位和可调度显存 MiB。一个 Exactly 请求的两个 capacity.requests 必须由同一设备满足。CEL 选择器固定 UUID。kube-scheduler 最终校验并记录 shareID 及 consumedCapacity。单副本 planner 每三秒读取快照，仅为安装命名空间中仍在等待绑定、UID 和引用匹配的存活 Pod 预留逻辑配额。Pod 结束、删除或同名重建后，空 Claim 不再占用预留。任何命名空间中已有 DRA 分配的 Claim 始终按 status 扣账，直到分配释放。Pod 是 Claim 的 owner。创建 Claim 成功后才移除 gate，失败重试检查 Pod UID 和配额。默认调度器完成最终的节点约束检查。

调度器用 `gpu.dynfas.io/expected-sms` 记录对齐后的 SM 数。节点驱动根据实际 DRA 配额和本机库存复算，不一致时拒绝准备。未携带该注解的旧 Claim 使用节点复算值。驱动把 `shareID` 写入 `HAMI_GREEN_ALLOCATION_ID`，把整数 SM 数写入 `HAMI_GREEN_EXPECTED_SMS`，Core 会按实际切分结果再校验一次。节点驱动用 Claim UID 创建独立的 CDI 文件，向 kubelet 返回 NVIDIA UUID 和 DynFAS share 两个 CDI ID。每个容器在自己的 /tmp 记显存账，共用同一宿主机 /var/lib/dynfas/ledger。Unprepare 只删除自己的 CDI 文件。实际执行进程持有 Green Context 和文件锁，进程退出时锁自动释放。节点插件预先创建的 CUDA 句柄无法直接移交给另一个进程。

## 为什么还会遇到冲突

[green_partition.c](https://github.com/jfboy233/HAMi-core-greencontext/blob/265ce802a7e8251597024a2c5a429586095b3022/src/cuda/green_partition.c) 在第一次支持的 Stream 创建时执行切分。部分配额使用 floor(total × percent / 100 / grain) × grain，100% 走整卡路径。不同进程可以从重叠候选开始，进程内的分组序号也没有跨进程物理身份保证。

- Core 持有账本字节 0 的准入锁，先探测完整批次。部分资源被占用时可组合来自同次 split 的离散完整组。例如 A A 空 空 B B 空 空 中的四个空闲组可以尝试合并。驱动必须接受组合，且复测集合必须与预期并集相符。余量、部分占用的组、采样不足或其他分配冲突仍可能导致失败。
- 首个进程排他领取 SM 后将锁转为共享读锁。相同 shareID 的其他进程独立创建 Context，只有配额和实际集合完全一致时才可加入。最后一个进程退出后释放。不同分配必须共用相同账本 inode，且使用不同 shareID。未参与协议的进程不受此约束。探测仍可能临时使用其他分配已占用的 SM。

## 论文算法对应关系

- 式 1–4 和算法 1 以各维经验 CDF 计算节点碎片概率。节点成功概率为 CPU 和 RAM 的 CDF 乘积，再乘各卡 SM 可行概率与显存 CDF 乘积中的最大值。SM 可行概率对满足剩余百分比、最小粒度和剩余完整组数的历史需求权重求和。100% 使用整卡路径。剩余组数来自 Claim 预留和分配的推算，具体组由 Core 在运行时确认。遍历可行节点和 GPU，选择放置后减放置前的最小 ΔP。节点数量固定，比较时可省略集群平均值的共同分母。相同时按节点名和设备名排序。
- 算法 1 的初始输入 D 由 Helm 的 demandProfile 给定，每行记录 CPU 毫核、主存字节、SM 百分比和显存 MiB。对每维独立统计频数，重复行贡献多次。按 Pod 创建时间处理，同秒按名称打破平局。只用实际请求模拟和扣账。无可行解的 Pod 保留 gate 并在下轮重试。
- 保留式 8–9 的双窗口拟合和漂移检测。短窗按新 Pod UID 采样，每条权重 1，长期先验总权重 0.1。各维相似度 α 取两个直方图的重叠质量，即 1 减总变差距离。使用 αHlong + (1 − α)Hshort 评分，α 不高于阈值时同步长期分布。重启后历史重新初始化，Claim 占用从 API 恢复。暂不实现式 10–11 的虚拟用量和算法 2 的优先级逻辑。
- 原型限定单个普通容器和单 GPU。容器内可启动多个独立 CUDA 进程共享分配，使用 Primary Context 和显式非阻塞 Stream，可选实验性默认流桥接。每张卡逻辑百分比独立计量，未回收取整余量。适合先在同构节点实验。调度前置控制器尚未覆盖 PVC、跨 Pod 亲和性等全部约束，选定 UUID 后原生调度器若无法绑定，需删 Pod 重建。显存沿用软件配额，无 HBM 物理放置。

## 从观测走向闭环

已实现的关联键是 DYNFAS_CLAIM_UID 和 DYNFAS_GPU_UUID。节点侧 tools/ledger.py 只读 /proc/locks，通过设备号和 inode 匹配账本，结合进程环境输出 Claim UID、shareID、PID、SM ID 和是否持有准入锁。支持独占写锁和共享读锁，并过滤位于 SMID 范围以上的成员锁。进程可能在采样时退出，权限不足时 Claim 为空。读取结果仅用于诊断。

下一版建议让运行库在真正提交 SM 锁后向节点 Unix socket 发送 Claim UID、GPU UUID、实际集合及错误码。节点校验对端进程身份与锁，区分 Planned、Prepared、Active、Failed，向 planner 提供反馈。按最大可行组数过滤候选，用失败率修正同分选择。保留运行时最终裁决。持锁进程未退出前禁止回收物理分区。对持续失败的任务，由上层工作负载控制器在删除旧 Pod、释放旧 Claim 后重新创建，避免对已有分配直接换卡。
