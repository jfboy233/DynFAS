package policy

import "fmt"

// History estimates D independently in each dimension (paper, Eqs. 8–9).
type History struct {
	window    int
	threshold float64
	short     []Demand
	long      Model
	Fit       Model
}

func NewHistory(seed Model, window int, threshold float64) (*History, error) {
	if window < 1 || !(threshold >= 0 && threshold <= 1) {
		return nil, fmt.Errorf("invalid window or drift threshold")
	}
	return &History{window: window, threshold: threshold, long: seed, Fit: seed}, nil
}
func (h *History) Observe(d Demand) (alpha [4]float64, drift [4]bool) {
	h.short = append(h.short, d)
	if len(h.short) > h.window {
		h.short = h.short[1:]
	}
	for i, long := range h.long {
		recent := Hist{}
		for _, row := range h.short {
			recent[row[i]]++
		}
		// Total prior mass of 0.1, versus 1 for each observation.
		for x, w := range long {
			recent[x] += 0.1 * w
		}
		for x, w := range recent {
			recent[x] = w / (float64(len(h.short)) + 0.1)
			// Overlap coefficient = 1 - total variation distance.
			alpha[i] += min(recent[x], long[x])
		}
		alpha[i] = min(1, alpha[i])
		fit := Hist{}
		for x, w := range recent {
			fit[x] = alpha[i]*long[x] + (1-alpha[i])*w
		}
		h.Fit[i] = fit
		if alpha[i] <= h.threshold {
			h.long[i] = fit
			drift[i] = true
		}
	}
	return alpha, drift
}
