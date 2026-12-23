package main

import (
	"github.com/jfboy233/DynFAS/internal/policy"
	v "k8s.io/api/core/v1"
	r "k8s.io/api/resource/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/dynamic-resource-allocation/cel"
	dra "k8s.io/dynamic-resource-allocation/structured"
	"testing"
)

type classes struct{ c *r.DeviceClass }

func (l classes) List() ([]*r.DeviceClass, error)         { return []*r.DeviceClass{l.c}, nil }
func (l classes) Get(name string) (*r.DeviceClass, error) { return l.c, nil }

// Real kube-scheduler structured DRA allocator, including CEL and capacity accounting.
func TestKubernetesDRA(t *testing.T) {
	ctx := t.Context()
	cls := &r.DeviceClass{ObjectMeta: meta.ObjectMeta{Name: class}}
	cls.Spec.Selectors = []r.DeviceSelector{{CEL: &r.CELDeviceSelector{Expression: "device.driver == 'gpu.dynfas.io'"}}}
	node := &v.Node{ObjectMeta: meta.ObjectMeta{Name: "worker"}}
	other := testCard
	other.UUID = "GPU-00000000-1111-1111-1111-111111111111"
	slice := &r.ResourceSlice{ObjectMeta: meta.ObjectMeta{Name: "inventory"}, Spec: r.ResourceSliceSpec{
		Driver: driver, Pool: r.ResourcePool{Name: node.Name, Generation: 1, ResourceSliceCount: 1}, NodeName: &node.Name,
		Devices: []r.Device{other.device(), testCard.device()}}}
	a, e := dra.NewAllocator(ctx, dra.Features{ConsumableCapacity: true}, dra.AllocatedState{}, classes{cls}, []*r.ResourceSlice{slice}, cel.NewCache(8, cel.Features{}))
	if e != nil {
		t.Fatal(e)
	}
	choice := policy.Choice{Node: node.Name, GPU: testCard.id()}
	for _, tc := range []struct {
		sm, mem int64
		ok      bool
	}{{50, 40960, true}, {71, 40960, false}, {30, 62000, false}} {
		p := makeClaim(pod("p"), choice, policy.Demand{0, 0, 30, 20480})
		p.UID = "claim-p"
		q := makeClaim(pod("q"), choice, policy.Demand{0, 0, tc.sm, tc.mem})
		q.UID = "claim-q"
		got, e := a.Allocate(ctx, node, []*r.ResourceClaim{p, q})
		if e != nil || tc.ok != (len(got) == 2) {
			t.Fatalf("%+v allocations=%v err=%v", tc, got, e)
		}
		if !tc.ok {
			continue
		}
		p.Status.Allocation = &got[0]
		n := NodeDriver{node: node.Name, cards: map[string]Card{testCard.id(): testCard}, dir: t.TempDir()}
		if _, err := n.prepare(p); err != nil {
			t.Fatalf("prepare DRA result: %v, allocation=%v", err, got)
		}
	}
}
