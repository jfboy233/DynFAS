package main

import (
	"context"
	"encoding/json"
	"github.com/jfboy233/DynFAS/internal/policy"
	v "k8s.io/api/core/v1"
	r "k8s.io/api/resource/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	kp "k8s.io/dynamic-resource-allocation/kubeletplugin"
	"k8s.io/utils/ptr"
	"os"
	"strings"
	"testing"
)

var testCard = Card{"GPU-a1111111-1111-1111-1111-111111111111", 132, 8, 16, 81920}

func pod(name string) *v.Pod {
	p := &v.Pod{ObjectMeta: meta.ObjectMeta{Name: name, UID: types.UID(name), Namespace: "lab", ResourceVersion: "1", Annotations: map[string]string{driver + "/sm": "60", driver + "/memory-mib": "20480"}}}
	p.Spec.SchedulingGates = []v.PodSchedulingGate{{Name: gate}}
	p.Spec.Containers = []v.Container{{Name: "app", Resources: v.ResourceRequirements{Claims: []v.ResourceClaim{{Name: "gpu"}}}}}
	p.Spec.ResourceClaims = []v.PodResourceClaim{{Name: "gpu", ResourceClaimName: ptr.To("dynfas-" + name)}}
	return p
}
func TestPlanAndRestart(t *testing.T) {
	ctx := context.Background()
	a, b := pod("a"), pod("b")
	model, err := policy.Distribution([][]int64{{0, 0, 60, 20480}})
	if err != nil {
		t.Fatal(err)
	}
	node := &v.Node{ObjectMeta: meta.ObjectMeta{Name: "worker", Labels: map[string]string{driver + "/enabled": "true"}}}
	node.Status.Conditions = []v.NodeCondition{{Type: v.NodeReady, Status: v.ConditionTrue}}
	rs := &r.ResourceSlice{ObjectMeta: meta.ObjectMeta{Name: "worker-slice"}}
	rs.Spec = r.ResourceSliceSpec{NodeName: &node.Name, Pool: r.ResourcePool{Name: node.Name, ResourceSliceCount: 1}, Driver: driver, Devices: []r.Device{testCard.device()}}
	k := fake.NewClientset(a, b, node, rs)
	for i := 0; i < 2; i++ {
		h, _ := policy.NewHistory(model, 64, 0.8)
		if e := newPlanner("lab", h).cycle(ctx, k); e != nil {
			t.Fatal(e)
		}
		cs, e := k.ResourceV1().ResourceClaims("lab").List(ctx, meta.ListOptions{})
		if e != nil || len(cs.Items) != 1 {
			t.Fatalf("double booking: %v %v", cs, e)
		}
		c := cs.Items[0]
		id, s, m := pending(&c)
		if c.Annotations[expectedSM] != "72" || id != testCard.id() || s != 60 || m != 20480 || !meta.IsControlledBy(&c, a) || !strings.Contains(c.Spec.Devices.Requests[0].Exactly.Selectors[0].CEL.Expression, testCard.UUID) {
			t.Fatal(c)
		}
		for _, name := range []string{"a", "b"} {
			p, e := k.CoreV1().Pods("lab").Get(ctx, name, meta.GetOptions{})
			if e != nil || (len(p.Spec.SchedulingGates) == 0) != (name == "a") {
				t.Fatalf("gate %s: %v", name, e)
			}
		}
	}
}
func TestCDI(t *testing.T) {
	ctx := context.Background()
	c := makeClaim(pod("demo"), policy.Choice{GPU: testCard.id(), Node: "worker"}, policy.Demand{0, 0, 30, 20480})
	c.UID = "abc-123"
	c.Status.Allocation = &r.AllocationResult{}
	c.Status.Allocation.Devices.Results = []r.DeviceRequestAllocationResult{{Pool: "worker", Driver: driver, Device: testCard.id(), Request: "gpu", ShareID: ptr.To(types.UID("s")), ConsumedCapacity: c.Spec.Devices.Requests[0].Exactly.Capacity.Requests}}
	n := &NodeDriver{node: "worker", cards: map[string]Card{testCard.id(): testCard}, dir: t.TempDir()}
	for i := 0; i < 2; i++ {
		n.bridge = i == 1
		d, e := n.prepare(c)
		if e != nil {
			t.Fatal(e)
		}
		if d.CDIDeviceIDs[0] != "nvidia.com/gpu="+testCard.UUID || *d.ShareID != "s" {
			t.Fatal(d)
		}
		b, e := os.ReadFile(n.file(c.UID))
		if e != nil || !json.Valid(b) {
			t.Fatal(e)
		}
		for _, want := range []string{
			"CUDA_DEVICE_MEMORY_LIMIT=20480m", "CUDA_DEVICE_SM_LIMIT=30", "libvgpu.so",
			"/var/lib/dynfas/ledger", "dynfas-abc-123.cache", "HAMI_GREEN_EXPECTED_SMS=32",
			"HAMI_GREEN_ALLOCATION_ID=s", []string{"HAMI_GREEN_DEFAULT_STREAM=0", "HAMI_GREEN_DEFAULT_STREAM=1"}[i],
		} {
			if !strings.Contains(string(b), want) {
				t.Fatal(want)
			}
		}
	}
	c.Annotations[expectedSM] = "40"
	if _, e := n.prepare(c); e == nil {
		t.Fatal("stale inventory mismatch accepted")
	}
	delete(c.Annotations, expectedSM)
	c.Status.Allocation.Devices.Results[0].ShareID = ptr.To(types.UID("invalid/id"))
	if _, e := n.prepare(c); e == nil {
		t.Fatal("unsupported share ID accepted")
	}
	c.Status.Allocation.Devices.Results[0].ShareID = ptr.To(types.UID("s"))
	c.Status.Allocation.Devices.Results[0].Pool = "wrong"
	if _, e := n.prepare(c); e == nil {
		t.Fatal("wrong pool")
	}
	for i := 0; i < 2; i++ {
		r, e := n.UnprepareResourceClaims(ctx, []kp.NamespacedObject{{UID: c.UID}})
		if e != nil || r[c.UID] != nil {
			t.Fatal(e, r)
		}
	}
	if _, e := os.Stat(n.file(c.UID)); !os.IsNotExist(e) {
		t.Fatal("stale CDI")
	}
}

func TestReservationLifetime(t *testing.T) {
	for _, tc := range []struct {
		name    string
		blocked bool
	}{
		{"pending", true}, {"allocated", true}, {"completed", false}, {"failed", false}, {"orphaned", false},
		{"recreated", false}, {"deleting", false}, {"claim-deleting", false}, {"orphaned-allocation", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			a, b := pod("a"), pod("b")
			a.Spec.SchedulingGates = nil
			c := makeClaim(a, policy.Choice{GPU: testCard.id(), Node: "worker", ActualSM: 72}, policy.Demand{0, 0, 60, 20480})
			c.UID = "claim-a"
			now := meta.Now()
			switch tc.name {
			case "allocated", "orphaned-allocation", "completed":
				a.Status.Phase = v.PodSucceeded
				a.Spec.NodeName = "worker"
			case "failed":
				a.Status.Phase = v.PodFailed
			case "deleting":
				a.DeletionTimestamp = &now
			case "claim-deleting":
				c.DeletionTimestamp = &now
			case "recreated":
				a.UID = "new-a"
			}
			if tc.name == "allocated" || tc.name == "orphaned-allocation" {
				c.Status.Allocation = &r.AllocationResult{}
				c.Status.Allocation.Devices.Results = []r.DeviceRequestAllocationResult{{Driver: driver, Device: testCard.id(), ConsumedCapacity: c.Spec.Devices.Requests[0].Exactly.Capacity.Requests}}
			}
			node := &v.Node{ObjectMeta: meta.ObjectMeta{Name: "worker", Labels: map[string]string{driver + "/enabled": "true"}}}
			node.Status.Conditions = []v.NodeCondition{{Type: v.NodeReady, Status: v.ConditionTrue}}
			rs := &r.ResourceSlice{ObjectMeta: meta.ObjectMeta{Name: "worker-slice"}}
			rs.Spec = r.ResourceSliceSpec{NodeName: &node.Name, Pool: r.ResourcePool{Name: node.Name, ResourceSliceCount: 1}, Driver: driver, Devices: []r.Device{testCard.device()}}
			k := fake.NewClientset(b, node, rs, c)
			if !strings.HasPrefix(tc.name, "orphaned") {
				if e := k.Tracker().Add(a); e != nil {
					t.Fatal(e)
				}
			}
			m, _ := policy.Distribution([][]int64{{0, 0, 60, 20480}})
			h, _ := policy.NewHistory(m, 64, .8)
			if e := newPlanner("lab", h).cycle(ctx, k); e != nil {
				t.Fatal(e)
			}
			result, e := k.CoreV1().Pods("lab").Get(ctx, "b", meta.GetOptions{})
			if e != nil {
				t.Fatal(e)
			}
			if (len(result.Spec.SchedulingGates) != 0) != tc.blocked {
				t.Fatalf("unexpected gate %v", result.Spec.SchedulingGates)
			}
		})
	}
}
