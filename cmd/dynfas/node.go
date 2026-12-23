package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/jfboy233/DynFAS/internal/policy"
	r "k8s.io/api/resource/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	kp "k8s.io/dynamic-resource-allocation/kubeletplugin"
	rs "k8s.io/dynamic-resource-allocation/resourceslice"
	"k8s.io/utils/ptr"
)

const (
	driver = "gpu.dynfas.io"
	smKey  = driver + "/sm"
	memKey = driver + "/memoryMiB"
	root   = "/var/lib/dynfas"
)

type Card struct {
	UUID                         string
	SM, Grain, Groups, MemoryMiB int64
}

func (c Card) id() string { return strings.ToLower(c.UUID) }
func (c Card) gpu() policy.GPU {
	return policy.GPU{ID: c.id(), Total: c.SM, Grain: c.Grain, Groups: c.Groups, Free: policy.Demand{0, 0, 100, c.MemoryMiB}}
}
func q(n int64) resource.Quantity { return *resource.NewQuantity(n, resource.DecimalSI) }
func (c Card) device() r.Device {
	return r.Device{Name: c.id(), AllowMultipleAllocations: ptr.To(true),
		Attributes: map[r.QualifiedName]r.DeviceAttribute{
			"uuid": {StringValue: ptr.To(c.UUID)}, "total": {IntValue: ptr.To(c.SM)},
			"grain": {IntValue: ptr.To(c.Grain)}, "groups": {IntValue: ptr.To(c.Groups)},
		},
		Capacity: map[r.QualifiedName]r.DeviceCapacity{smKey: {Value: q(100)}, memKey: {Value: q(c.MemoryMiB)}}}
}

type NodeDriver struct {
	node, dir string
	bridge    bool
	cards     map[string]Card
	cancel    context.CancelFunc
}

func (n *NodeDriver) HandleError(ctx context.Context, err error, msg string) {
	log.Printf("driver %s: %v", msg, err)
	if !errors.Is(err, kp.ErrRecoverable) {
		n.cancel()
	}
}
func runNode(ctx context.Context, k kubernetes.Interface) error {
	node := os.Getenv("NODE_NAME")
	if node == "" {
		return errors.New("missing NODE_NAME")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	n := &NodeDriver{node: node, bridge: os.Getenv("HAMI_GREEN_DEFAULT_STREAM") == "1", dir: "/var/run/cdi", cards: map[string]Card{}, cancel: cancel}
	var cards []Card
	b, e := os.ReadFile(root + "/inventory.json")
	if e != nil {
		return e
	}
	if e = json.Unmarshal(b, &cards); e != nil {
		return e
	}
	if len(cards) == 0 {
		return errors.New("empty inventory")
	}
	info, e := os.Stat(root + "/libvgpu.so")
	if e != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return errors.New("missing runtime library")
	}
	if st, err := os.Stat(root + "/ledger"); err != nil || !st.IsDir() {
		return errors.New("missing SM ledger directory")
	}
	var devices []r.Device
	for _, c := range cards {
		c.UUID = "GPU-" + strings.TrimPrefix(c.id(), "gpu-")
		if !gpuID.MatchString(c.UUID) || c.MemoryMiB < 1 || c.Grain < 1 || c.Groups < 1 || c.SM < 1 || c.Groups > c.SM/c.Grain || n.cards[c.id()].UUID != "" {
			return fmt.Errorf("invalid or duplicate GPU %+v", c)
		}
		n.cards[c.id()] = c
		devices = append(devices, c.device())
	}
	kroot := os.Getenv("KUBELET_ROOT")
	if kroot == "" {
		kroot = "/var/lib/kubelet"
	}
	h, e := kp.Start(ctx, n, kp.RegistrarDirectoryPath(filepath.Join(kroot, "plugins_registry")), kp.PluginDataDirectoryPath(filepath.Join(kroot, "plugins", driver)), kp.KubeClient(k), kp.NodeName(node), kp.DriverName(driver))
	if e != nil {
		return e
	}
	defer h.Stop()
	e = h.PublishResources(ctx, rs.DriverResources{Pools: map[string]rs.Pool{node: {Slices: []rs.Slice{{Devices: devices}}}}})
	if e != nil {
		return e
	}
	log.Printf("publishing node=%s GPUs=%d", node, len(cards))
	<-ctx.Done()
	return ctx.Err()
}

var gpuID = regexp.MustCompile("^GPU-[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$")

// Matches the allocation ID accepted by green_member_open in Core.
var shareRE = regexp.MustCompile("^[A-Za-z0-9_.-]{1,128}$")
var uidRE = regexp.MustCompile("^[a-z0-9-]{1,64}$")

func amount(m map[r.QualifiedName]resource.Quantity, key r.QualifiedName) int64 {
	v := m[key]
	x, ok := v.AsInt64()
	if !ok || x <= 0 {
		return 0
	}
	return x
}
func (n *NodeDriver) file(id types.UID) string {
	return filepath.Join(n.dir, "dynfas-"+string(id)+".json")
}
func (n *NodeDriver) prepare(c *r.ResourceClaim) (kp.Device, error) {
	var empty kp.Device
	if !uidRE.MatchString(string(c.UID)) || c.Status.Allocation == nil || len(c.Status.Allocation.Devices.Results) != 1 {
		return empty, errors.New("expected one allocated device")
	}
	a := c.Status.Allocation.Devices.Results[0]
	card, ok := n.cards[a.Device]
	sm, mem := amount(a.ConsumedCapacity, smKey), amount(a.ConsumedCapacity, memKey)
	aligned := card.gpu().Aligned(sm)
	if !ok || a.Driver != driver || a.Pool != n.node || a.ShareID == nil || !shareRE.MatchString(string(*a.ShareID)) || aligned == 0 || mem == 0 || mem > card.MemoryMiB {
		return empty, fmt.Errorf("invalid allocation for %s: check DRAConsumableCapacity, node and grain", c.Name)
	}
	if len(c.Spec.Devices.Requests) != 1 {
		return empty, errors.New("one request required")
	}
	req := c.Spec.Devices.Requests[0]
	if req.Exactly == nil || req.Name != a.Request || req.Exactly.Capacity == nil || amount(req.Exactly.Capacity.Requests, smKey) != sm || amount(req.Exactly.Capacity.Requests, memKey) != mem {
		return empty, errors.New("explicit request and consumed capacity mismatch")
	}
	if planned, ok := c.Annotations[expectedSM]; ok && planned != fmt.Sprint(aligned) {
		return empty, fmt.Errorf("claim %s expects %s SMs, node inventory gives %d", c.Name, planned, aligned)
	}
	id := string(c.UID)
	share := string(*a.ShareID)
	bridge := "0"
	if n.bridge {
		bridge = "1"
	}
	// Use a container-private cache. Only the inode of the per-GPU ledger is shared.
	edits := map[string]any{
		"env": []string{
			"HAMI_SM_BACKEND=green",
			"HAMI_GREEN_ALLOCATION_ID=" + share,
			fmt.Sprintf("HAMI_GREEN_EXPECTED_SMS=%d", aligned),
			"HAMI_GREEN_DEFAULT_STREAM=" + bridge,
			fmt.Sprintf("CUDA_DEVICE_SM_LIMIT=%d", sm), fmt.Sprintf("CUDA_DEVICE_SM_LIMIT_0=%d", sm),
			fmt.Sprintf("CUDA_DEVICE_MEMORY_LIMIT=%dm", mem), fmt.Sprintf("CUDA_DEVICE_MEMORY_LIMIT_0=%dm", mem),
			"LD_PRELOAD=/opt/dynfas/libvgpu.so", "HAMI_GREEN_LEDGER_DIR=/run/dynfas/ledger",
			"CUDA_DEVICE_MEMORY_SHARED_CACHE=/tmp/dynfas-" + id + ".cache", "DYNFAS_CLAIM_UID=" + id, "DYNFAS_GPU_UUID=" + card.UUID},
		"mounts": []any{
			map[string]any{"hostPath": root + "/libvgpu.so", "containerPath": "/opt/dynfas/libvgpu.so", "options": []string{"bind", "ro"}},
			map[string]any{"hostPath": root + "/ledger", "containerPath": "/run/dynfas/ledger", "options": []string{"bind", "rw"}},
		}}
	spec := map[string]any{"cdiVersion": "0.6.0", "kind": driver + "/share", "devices": []any{map[string]any{"name": id, "containerEdits": edits}}}
	data, e := json.Marshal(spec)
	if e != nil {
		return empty, e
	}
	f, e := os.CreateTemp(n.dir, ".dynfas-*")
	if e != nil {
		return empty, e
	}
	defer os.Remove(f.Name())
	_, e = f.Write(data)
	ce := f.Close()
	if e != nil {
		return empty, e
	}
	if ce != nil {
		return empty, ce
	}
	if e = os.Rename(f.Name(), n.file(c.UID)); e != nil {
		return empty, e
	}
	log.Printf("prepared claim=%s uid=%s share=%s gpu=%s sm=%d%% aligned=%d memoryMiB=%d", c.Name, id, share, card.UUID, sm, aligned, mem)
	return kp.Device{Requests: []string{a.Request}, PoolName: a.Pool, DeviceName: a.Device, ShareID: a.ShareID,
		CDIDeviceIDs: []string{"nvidia.com/gpu=" + card.UUID, driver + "/share=" + id}}, nil
}
func (n *NodeDriver) PrepareResourceClaims(ctx context.Context, claims []*r.ResourceClaim) (map[types.UID]kp.PrepareResult, error) {
	out := map[types.UID]kp.PrepareResult{}
	for _, c := range claims {
		d, e := n.prepare(c)
		if e != nil {
			out[c.UID] = kp.PrepareResult{Err: e}
		} else {
			out[c.UID] = kp.PrepareResult{Devices: []kp.Device{d}}
		}
	}
	return out, nil
}
func (n *NodeDriver) UnprepareResourceClaims(ctx context.Context, claims []kp.NamespacedObject) (map[types.UID]error, error) {
	out := map[types.UID]error{}
	for _, c := range claims {
		if !uidRE.MatchString(string(c.UID)) {
			out[c.UID] = errors.New("invalid uid")
			continue
		}
		e := os.Remove(n.file(c.UID))
		if os.IsNotExist(e) {
			e = nil
		}
		out[c.UID] = e
	}
	return out, nil
}
