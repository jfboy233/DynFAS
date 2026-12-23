// Package policy implements DynFAS Algorithm 1 for one GPU per job.
package policy

import (
	"fmt"
	"math"
)

const (
	CPU = iota
	RAM
	SM
	VRAM
)

// Demand units: millicores, bytes, percentage points, MiB.
type Demand [4]int64
type GPU struct {
	ID                   string
	Free                 Demand
	Total, Grain, Groups int64
}
type Node struct {
	Name string
	Free Demand
	GPUs []GPU
}
type Choice struct {
	Node, GPU string
	Delta     float64
	ActualSM  int64
}

// As in green_partition.c: the full-device path also owns any remainder.
func (g GPU) Aligned(p int64) int64 {
	if p <= 0 || p > 100 || g.Total <= 0 || g.Grain <= 0 {
		return 0
	}
	if p == 100 {
		return g.Total
	}
	n := g.Total * p / 100 / g.Grain
	if n > g.Groups {
		return 0
	}
	return n * g.Grain
}

type Hist map[int64]float64

func (h Hist) CDF(r int64) float64 {
	var p float64
	for x, w := range h {
		if x <= r {
			p += w
		}
	}
	return min(1, p)
}

type Model [4]Hist

// Algorithm 1 accepts an initial empirical demand distribution D.
// Repeated rows represent repeated observations.
func Distribution(samples [][]int64) (Model, error) {
	var m Model
	if len(samples) == 0 {
		return m, fmt.Errorf("empty demand profile")
	}
	for i := range m {
		m[i] = Hist{}
	}
	for _, row := range samples {
		if len(row) != 4 || row[CPU] < 0 || row[RAM] < 0 || row[SM] < 1 || row[SM] > 100 || row[VRAM] < 1 {
			return Model{}, fmt.Errorf("invalid demand row %v", row)
		}
		for i, x := range row {
			m[i][x] += 1 / float64(len(samples))
		}
	}
	return m, nil
}

// Eq. 1–3. Evaluate a hypothetical placement without mutating the snapshot.
func (m Model) Frag(n *Node, gpu string, d Demand) float64 {
	best := 0.0
	for _, g := range n.GPUs {
		f := g.Free
		if g.ID == gpu {
			f[SM] -= d[SM]
			f[VRAM] -= d[VRAM]
		}
		best = max(best, m[SM].CDF(f[SM])*m[VRAM].CDF(f[VRAM]))
	}
	return 1 - best*m[CPU].CDF(n.Free[CPU]-d[CPU])*m[RAM].CDF(n.Free[RAM]-d[RAM])
}

// Pick minimizes the increase in node fragmentation for the real request.
func (m Model) Pick(nodes []*Node, v Demand) (Choice, bool) {
	best := Choice{Delta: math.Inf(1)}
	for _, n := range nodes {
		if n.Free[CPU] < v[CPU] || n.Free[RAM] < v[RAM] {
			continue
		}
		before := m.Frag(n, "", Demand{})
		for _, g := range n.GPUs {
			actual := g.Aligned(v[SM])
			if actual == 0 || g.Free[SM] < v[SM] || g.Free[VRAM] < v[VRAM] {
				continue
			}
			delta := m.Frag(n, g.ID, v) - before
			if delta < best.Delta-1e-12 || (math.Abs(delta-best.Delta) <= 1e-12 && (n.Name < best.Node || n.Name == best.Node && g.ID < best.GPU)) {
				best = Choice{n.Name, g.ID, delta, actual}
			}
		}
	}
	return best, best.Node != ""
}
