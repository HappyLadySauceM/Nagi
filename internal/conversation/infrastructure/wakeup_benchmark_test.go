package infrastructure

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
)

type claimProbe chan time.Time

func (p claimProbe) Process(_ context.Context, _ domain.Job) error {
	p <- time.Now()
	return nil
}

// BenchmarkWorkerWake measures local scheduling only. Use -benchtime=20x for the phase comparison.
// BenchmarkWorkerWake 只度量本地调度，阶段对照使用 -benchtime=20x。
func BenchmarkWorkerWake(b *testing.B) {
	for _, variant := range []string{"poll", "notify"} {
		b.Run(variant, func(b *testing.B) {
			var samples []time.Duration
			for i := 0; i < b.N; i++ {
				repo := &fakeJobRepo{}
				starts := make(claimProbe, 1)
				worker, err := NewWorker(repo, starts, WorkerOptions{Concurrency: 1, PollInterval: 200 * time.Millisecond}, discardLogger())
				if err != nil {
					b.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(b.Context(), 3*time.Second)
				done := make(chan error, 1)
				go func() { done <- worker.Run(ctx) }()
				for ctx.Err() == nil {
					repo.mu.Lock()
					initialized := repo.claimed != nil
					repo.mu.Unlock()
					if initialized {
						break
					}
					time.Sleep(time.Millisecond)
				}
				time.Sleep(time.Duration((i*37)%180) * time.Millisecond)
				repo.mu.Lock()
				begin := time.Now()
				repo.jobs = []domain.Job{makeJob(1, "A")}
				repo.mu.Unlock()
				if variant == "notify" {
					worker.Wake()
				}
				select {
				case started := <-starts:
					samples = append(samples, started.Sub(begin))
				case <-ctx.Done():
					cancel()
					b.Fatal("worker timeout")
				}
				cancel()
				if err := <-done; err != nil {
					b.Fatal(err)
				}
			}
			slices.Sort(samples)
			b.ReportMetric(0, "ns/op")
			b.ReportMetric(float64(samples[(len(samples)-1)/2].Microseconds()), "p50-us")
			b.ReportMetric(float64(samples[(len(samples)*95-1)/100].Microseconds()), "p95-us")
		})
	}
}
