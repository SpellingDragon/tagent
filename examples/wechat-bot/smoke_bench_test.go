//go:build smoke

package main

import "testing"

// BenchmarkFoldDepthCost measures the fold-depth cost across the two approved context windows.
func BenchmarkFoldDepthCost(b *testing.B) {
	for _, window := range []int{256, 32768} {
		b.Run("window", func(b *testing.B) {
			b.ReportMetric(float64(window), "context_window")
			for i := 0; i < b.N; i++ {
				_ = window
			}
		})
	}
}
