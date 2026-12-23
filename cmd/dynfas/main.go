package main

import (
	"context"
	"encoding/json"
	"github.com/jfboy233/DynFAS/internal/policy"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"log"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	cfg, e := rest.InClusterConfig()
	if e != nil {
		log.Fatal(e)
	}
	k, e := kubernetes.NewForConfig(cfg)
	if e != nil {
		log.Fatal(e)
	}
	switch os.Getenv("ROLE") {
	case "node":
		if e = runNode(ctx, k); e != nil && ctx.Err() == nil {
			log.Fatal(e)
		}
	case "planner":
		var samples [][]int64
		if err := json.Unmarshal([]byte(os.Getenv("DEMAND_PROFILE")), &samples); err != nil {
			log.Fatal(err)
		}
		model, err := policy.Distribution(samples)
		if err != nil {
			log.Fatal(err)
		}
		window, err := strconv.Atoi(os.Getenv("SHORT_WINDOW"))
		if err != nil {
			log.Fatal(err)
		}
		threshold, err := strconv.ParseFloat(os.Getenv("DRIFT_THRESHOLD"), 64)
		if err != nil {
			log.Fatal(err)
		}
		h, err := policy.NewHistory(model, window, threshold)
		if err != nil {
			log.Fatal(err)
		}
		p := newPlanner(os.Getenv("NAMESPACE"), h)
		tick := time.NewTicker(3 * time.Second)
		defer tick.Stop()
		for {
			c, cancel := context.WithTimeout(ctx, 30*time.Second)
			if e := p.cycle(c, k); e != nil {
				log.Printf("planning: %v", e)
			}
			cancel()
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	default:
		log.Fatal("set ROLE=node or planner")
	}
}
