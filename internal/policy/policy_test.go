package policy

import (
	"math"
	"testing"
)

func card(id string, sm, mem int64) GPU {
	return GPU{ID: id, Free: Demand{0, 0, sm, mem}, Total: 132, Grain: 8, Groups: 16}
}
func TestGrain(t *testing.T) {
	g := card("", 100, 80)
	for p, n := range map[int64]int64{0: 0, 5: 0, 30: 32, 50: 64, 100: 132, 101: 0} {
		if g.Aligned(p) != n {
			t.Fatal(p)
		}
	}
}
func TestFragmentationAndPairing(t *testing.T) {
	m := Model{Hist{1: 1}, Hist{1: 1}, Hist{30: .4, 70: .6}, Hist{20: .5, 60: .5}}
	a := &Node{"a", Demand{2, 2}, []GPU{card("a", 80, 10), card("b", 20, 70)}}
	if _, ok := m.Pick([]*Node{a}, Demand{1, 1, 50, 40}); ok {
		t.Fatal("mixed two cards")
	}
	b := &Node{"b", Demand{2, 2}, []GPU{card("c", 100, 80), card("d", 40, 30)}}
	if x := m.Frag(b, "c", Demand{1, 1, 40, 25}); math.Abs(x-.8) > 1e-8 {
		t.Fatal(x)
	}
	c, ok := m.Pick([]*Node{b}, Demand{1, 1, 35, 20})
	if !ok || c.GPU != "d" || c.Delta != 0 {
		t.Fatal(c)
	}
	if b.GPUs[0].Free[SM] != 100 {
		t.Fatal("simulation mutated snapshot")
	}
}
func TestDistribution(t *testing.T) {
	m, e := Distribution([][]int64{{1, 2, 30, 20}, {1, 2, 30, 20}, {1, 2, 70, 40}})
	if e != nil || math.Abs(m[SM].CDF(30)-2.0/3) > 1e-9 || m[SM].CDF(29) != 0 {
		t.Fatal(m, e)
	}
	for _, bad := range [][][]int64{nil, {{1}}, {{0, 1, 0, 1}}, {{1, 1, 101, 1}}} {
		if _, e := Distribution(bad); e == nil {
			t.Fatal(bad)
		}
	}
}

func TestDrift(t *testing.T) {
	m, _ := Distribution([][]int64{{1, 1, 20, 10}})
	h, e := NewHistory(m, 2, .8)
	if e != nil {
		t.Fatal(e)
	}
	_, drift := h.Observe(Demand{1, 1, 20, 10})
	if drift[SM] {
		t.Fatal("stable profile changed")
	}
	for i := 0; i < 2; i++ {
		_, drift = h.Observe(Demand{1, 1, 90, 10})
		if !drift[SM] || drift[VRAM] {
			t.Fatal(drift)
		}
	}
	if len(h.short) != 2 || math.Abs(h.Fit[SM][90]-.7690740729664106) > 1e-10 || math.Abs(h.long[SM].CDF(100)-1) > 1e-10 {
		t.Fatal(h.Fit)
	}
	if _, e = NewHistory(m, 0, .8); e == nil {
		t.Fatal("invalid window")
	}
}

func TestFragMatchesSMFeasibility(t *testing.T) {
	g := GPU{ID: "a", Total: 30, Grain: 8, Groups: 3, Free: Demand{0, 0, 100, 80}}
	n := &Node{Name: "worker", GPUs: []GPU{g}}
	for _, pct := range []int64{25, 26, 27, 30, 50, 80, 99, 100} {
		d := Demand{0, 0, pct, 20}
		m, _ := Distribution([][]int64{d[:]})
		_, ok := m.Pick([]*Node{n}, d)
		frag := m.Frag(n, "", Demand{})
		if ok != (pct >= 27) || frag != 0 && ok || frag != 1 && !ok {
			t.Fatalf("pct=%d ok=%v frag=%v", pct, ok, frag)
		}
	}
	m, _ := Distribution([][]int64{{0, 0, 25, 20}, {0, 0, 30, 20}, {0, 0, 50, 20}, {0, 0, 100, 20}})
	if got := m.Frag(n, "", Demand{}); got != .25 {
		t.Fatal(got)
	}
	if got := m.Frag(n, "a", Demand{0, 0, 50, 20}); got != .5 {
		t.Fatal(got)
	}
	if n.GPUs[0] != g {
		t.Fatal("hypothetical allocation changed snapshot")
	}
}

func TestCompleteGroupsLimit(t *testing.T) {
	g := GPU{ID: "g", Total: 32, Grain: 8, Groups: 2, Free: Demand{0, 0, 100, 80}}
	if !g.fitsSM(100) || g.Aligned(100) != 32 {
		t.Fatal("full GPU should bypass split")
	}
	g.Reserve(25, 20)
	if g.fitsSM(50) || !g.fitsSM(25) {
		t.Fatal(g)
	}
	g.Reserve(25, 20)
	if g.Free[SM] != 50 || g.fitsSM(25) {
		t.Fatal(g)
	}
}
