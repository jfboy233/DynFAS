package main

import (
	"context"
	"encoding/json"
	"fmt"
	"k8s.io/klog/v2"
	"log"
	"sort"
	"strconv"
	"strings"

	"github.com/jfboy233/DynFAS/internal/policy"
	v "k8s.io/api/core/v1"
	r "k8s.io/api/resource/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	helper "k8s.io/component-helpers/resource"
	"k8s.io/component-helpers/scheduling/corev1/nodeaffinity"
	"k8s.io/utils/ptr"
)

const gate = driver + "/plan"
const class = "dynfas-gpu"
const target = driver + "/target"
const expectedSM = driver + "/expected-sms"

type planner struct {
	namespace string
	history   *policy.History
	seen      map[types.UID]bool
}

func newPlanner(ns string, h *policy.History) *planner {
	if ns == "" {
		panic("namespace required")
	}
	return &planner{namespace: ns, history: h, seen: map[types.UID]bool{}}
}
func cpuMem(p *v.Pod) policy.Demand {
	req := helper.PodRequests(p, helper.PodResourcesOptions{})
	return policy.Demand{req.Cpu().MilliValue(), req.Memory().Value(), 0, 0}
}
func parse(p *v.Pod) (policy.Demand, error) {
	if len(p.Spec.Containers) != 1 || len(p.Spec.InitContainers) != 0 || len(p.Spec.ResourceClaims) != 1 || p.Spec.NodeName != "" {
		return policy.Demand{}, fmt.Errorf("expected one unbound container and claim")
	}
	ref := p.Spec.ResourceClaims[0]
	claims := p.Spec.Containers[0].Resources.Claims
	if ref.ResourceClaimName == nil || *ref.ResourceClaimName != "dynfas-"+p.Name || len(claims) != 1 || claims[0].Name != ref.Name || claims[0].Request != "" {
		return policy.Demand{}, fmt.Errorf("claim must reference dynfas-<pod> and be used by container")
	}
	d := cpuMem(p)
	sm, e := strconv.ParseInt(p.Annotations[driver+"/sm"], 10, 32)
	mem, err := strconv.ParseInt(p.Annotations[driver+"/memory-mib"], 10, 32)
	if e != nil || err != nil || sm <= 0 || sm > 100 || mem <= 0 {
		return d, fmt.Errorf("expected sm=1..100 and positive memory-mib")
	}
	d[2] = sm
	d[3] = mem
	return d, nil
}

func makeClaim(p *v.Pod, choice policy.Choice, d policy.Demand) *r.ResourceClaim {
	selector := fmt.Sprintf("device.driver == '%s' && device.attributes['%s'].uuid == 'GPU-%s'", driver, driver, strings.TrimPrefix(choice.GPU, "gpu-"))
	exact := &r.ExactDeviceRequest{DeviceClassName: class, AllocationMode: r.DeviceAllocationModeExactCount, Count: 1,
		Selectors: []r.DeviceSelector{{CEL: &r.CELDeviceSelector{Expression: selector}}},
		Capacity:  &r.CapacityRequirements{Requests: map[r.QualifiedName]resource.Quantity{smKey: q(d[2]), memKey: q(d[3])}}}
	c := &r.ResourceClaim{ObjectMeta: meta.ObjectMeta{Name: "dynfas-" + p.Name, Namespace: p.Namespace,
		Annotations:     map[string]string{target: choice.GPU, driver + "/node": choice.Node},
		OwnerReferences: []meta.OwnerReference{{APIVersion: "v1", Kind: "Pod", Name: p.Name, UID: p.UID, Controller: ptr.To(true)}}}}
	if choice.ActualSM > 0 {
		c.Annotations[expectedSM] = strconv.FormatInt(choice.ActualSM, 10)
	}
	c.Spec.Devices.Requests = []r.DeviceRequest{{Name: "gpu", Exactly: exact}}
	return c
}
func pending(c *r.ResourceClaim) (string, int64, int64) {
	reqs := c.Spec.Devices.Requests
	if len(reqs) != 1 || reqs[0].Exactly == nil || reqs[0].Exactly.Capacity == nil || reqs[0].Exactly.DeviceClassName != class {
		return "", 0, 0
	}
	m := reqs[0].Exactly.Capacity.Requests
	return c.Annotations[target], amount(m, smKey), amount(m, memKey)
}

// A pre-allocation reservation exists only while its live owner is waiting
// for this exact claim. The Pod may already have passed the scheduling gate.
func waitingOwner(c *r.ResourceClaim, owners map[types.UID]*v.Pod) *v.Pod {
	o := meta.GetControllerOf(c)
	if o == nil || o.APIVersion != "v1" || o.Kind != "Pod" || c.DeletionTimestamp != nil {
		return nil
	}
	p := owners[o.UID]
	if p == nil || p.Namespace != c.Namespace || p.Name != o.Name || p.DeletionTimestamp != nil || p.Spec.NodeName != "" ||
		c.Name != "dynfas-"+p.Name || len(p.Spec.ResourceClaims) != 1 || ptr.Deref(p.Spec.ResourceClaims[0].ResourceClaimName, "") != c.Name {
		return nil
	}
	return p
}

func ungate(ctx context.Context, k kubernetes.Interface, p *v.Pod) error {
	// Check resourceVersion so a deleted and recreated Pod cannot inherit this decision.
	b, _ := json.Marshal([]map[string]string{{"op": "test", "path": "/metadata/resourceVersion", "value": p.ResourceVersion}, {"op": "remove", "path": "/spec/schedulingGates/0"}})
	_, e := k.CoreV1().Pods(p.Namespace).Patch(ctx, p.Name, types.JSONPatchType, b, meta.PatchOptions{})
	return e
}
func ready(n *v.Node) bool {
	for _, cond := range n.Status.Conditions {
		if cond.Type == v.NodeReady {
			return cond.Status == v.ConditionTrue && !n.Spec.Unschedulable && n.Labels[driver+"/enabled"] == "true"
		}
	}
	return false
}
func suitable(p *v.Pod, n *v.Node) bool {
	ok, e := nodeaffinity.GetRequiredNodeAffinity(p).Match(n)
	if e != nil || !ok {
		return false
	}
	for _, t := range n.Spec.Taints {
		if t.Effect == v.TaintEffectPreferNoSchedule {
			continue
		}
		match := false
		for _, tol := range p.Spec.Tolerations {
			if tol.ToleratesTaint(klog.Background(), &t, false) {
				match = true
				break
			}
		}
		if !match {
			return false
		}
	}
	return true
}

type view struct {
	nodes map[string]*policy.Node
	byGPU map[string]*policy.Node
	raw   map[string]*v.Node
}

func (s *view) use(id string, sm, mem int64) {
	if n := s.byGPU[id]; n != nil {
		for i := range n.GPUs {
			g := &n.GPUs[i]
			if g.ID == id {
				g.Reserve(sm, mem)
				return
			}
		}
	}
}
func (s *view) host(name string, d policy.Demand) {
	if n := s.nodes[name]; n != nil {
		n.Free[0] -= d[0]
		n.Free[1] -= d[1]
	}
}
func snapshot(nodes []v.Node, slices []r.ResourceSlice) *view {
	s := &view{nodes: map[string]*policy.Node{}, raw: map[string]*v.Node{}, byGPU: map[string]*policy.Node{}}
	for i := range nodes {
		n := &nodes[i]
		if !ready(n) {
			continue
		}
		s.raw[n.Name] = n
		a := n.Status.Allocatable
		s.nodes[n.Name] = &policy.Node{Name: n.Name, Free: policy.Demand{a.Cpu().MilliValue(), a.Memory().Value(), 0, 0}}
	}
	for _, slice := range slices {
		sp := slice.Spec
		if sp.Driver != driver || sp.NodeName == nil || *sp.NodeName != sp.Pool.Name || sp.Pool.ResourceSliceCount != 1 {
			continue
		}
		n := s.nodes[*sp.NodeName]
		if n == nil {
			continue
		}
		for _, d := range sp.Devices {
			if !ptr.Deref(d.AllowMultipleAllocations, false) || s.byGPU[d.Name] != nil {
				continue
			}
			attr := func(k r.QualifiedName) int64 { return ptr.Deref(d.Attributes[k].IntValue, 0) }
			mem := d.Capacity[memKey].Value
			card := Card{UUID: ptr.Deref(d.Attributes["uuid"].StringValue, ""), SM: attr("total"), Grain: attr("grain"), Groups: attr("groups"), MemoryMiB: mem.Value()}
			if !gpuID.MatchString(card.UUID) || card.id() != d.Name || card.MemoryMiB <= 0 || card.Grain <= 0 || card.Groups <= 0 {
				continue
			}
			n.GPUs = append(n.GPUs, card.gpu())
			s.byGPU[d.Name] = n
		}
	}
	return s
}

func (pl *planner) cycle(ctx context.Context, k kubernetes.Interface) error {
	list := meta.ListOptions{}
	nodes, e := k.CoreV1().Nodes().List(ctx, list)
	if e != nil {
		return e
	}
	slices, e := k.ResourceV1().ResourceSlices().List(ctx, list)
	if e != nil {
		return e
	}
	s := snapshot(nodes.Items, slices.Items)
	if len(s.byGPU) == 0 {
		return fmt.Errorf("no ready DynFAS GPU with consumable capacity")
	}
	pods, e := k.CoreV1().Pods("").List(ctx, list)
	if e != nil {
		return e
	}
	claims, e := k.ResourceV1().ResourceClaims("").List(ctx, list)
	if e != nil {
		return e
	}
	owners := map[types.UID]*v.Pod{}

	active := map[types.UID]bool{}
	var queue []*v.Pod
	for i := range pods.Items {
		p := &pods.Items[i]
		if p.Status.Phase == v.PodSucceeded || p.Status.Phase == v.PodFailed {
			continue
		}
		owners[p.UID] = p
		if p.Spec.NodeName != "" {
			s.host(p.Spec.NodeName, cpuMem(p))
			continue
		}
		if p.Namespace == pl.namespace && p.DeletionTimestamp == nil && len(p.Spec.SchedulingGates) == 1 && p.Spec.SchedulingGates[0].Name == gate {
			active[p.UID] = true
			queue = append(queue, p)
		}
	}
	existing := map[string]*r.ResourceClaim{}
	for uid := range pl.seen {
		if !active[uid] {
			delete(pl.seen, uid)
		}
	}
	for i := range claims.Items {
		c := &claims.Items[i]
		if c.Namespace == pl.namespace {
			existing[c.Name] = c
		}
		// A live DRA allocation stays authoritative even after Pod termination.
		if a := c.Status.Allocation; a != nil {
			for _, d := range a.Devices.Results {
				if d.Driver == driver {
					s.use(d.Device, amount(d.ConsumedCapacity, smKey), amount(d.ConsumedCapacity, memKey))
				}
			}
		}
		if c.Namespace != pl.namespace {
			continue
		}
		p := waitingOwner(c, owners)
		if p == nil {
			continue
		}
		id, sm, mem := pending(c)
		if id == "" {
			continue
		}
		if c.Status.Allocation == nil {
			s.use(id, sm, mem)
		}
		s.host(c.Annotations[driver+"/node"], cpuMem(p))
	}
	sort.Slice(queue, func(i, j int) bool {
		a, b := queue[i], queue[j]
		if !a.CreationTimestamp.Equal(&b.CreationTimestamp) {
			return a.CreationTimestamp.Before(&b.CreationTimestamp)
		}
		return a.Name < b.Name
	})
	for _, p := range queue {
		d, err := parse(p)
		if err != nil {
			log.Printf("invalid %s: %v", p.Name, err)
			continue
		}
		if c := existing["dynfas-"+p.Name]; c != nil {
			id, sm, mem := pending(c)
			if !meta.IsControlledBy(c, p) || c.DeletionTimestamp != nil || id == "" || sm != d[2] || mem != d[3] {
				log.Printf("incompatible claim %s", c.Name)
				continue
			}
		} else {
			if !pl.seen[p.UID] {
				alpha, drift := pl.history.Observe(d)
				pl.seen[p.UID] = true
				log.Printf("observe pod=%s alpha=%.3f drift=%v", p.Name, alpha, drift)
			}
			var candidates []*policy.Node
			for name, n := range s.nodes {
				if suitable(p, s.raw[name]) {
					candidates = append(candidates, n)
				}
			}
			choice, ok := pl.history.Fit.Pick(candidates, d)
			if !ok {
				log.Printf("waiting pod=%s request=%v", p.Name, d)
				continue
			}
			c := makeClaim(p, choice, d)
			if _, e = k.ResourceV1().ResourceClaims(pl.namespace).Create(ctx, c, meta.CreateOptions{}); e != nil {
				return e
			}
			s.use(choice.GPU, d[2], d[3])
			s.host(choice.Node, d)
			log.Printf("plan pod=%s node=%s gpu=%s delta=%.6f aligned=%d", p.Name, choice.Node, choice.GPU, choice.Delta, choice.ActualSM)
		}
		if e = ungate(ctx, k, p); e != nil {
			return e
		}
	}
	return nil
}
