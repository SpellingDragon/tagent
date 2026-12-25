package governance

import (
	"fmt"
	"sync"
	"time"
)

// BudgetConfig configures the sliding window budget gate.
type BudgetConfig struct {
	// Window is the width of the sliding window.
	Window time.Duration
	// BucketCount is how many buckets the window is cut into.
	BucketCount int
	// MaxHighRisk is how many high-grade calls one window admits.
	MaxHighRisk int
	// MaxMediumRisk is how many medium-grade calls one window admits.
	MaxMediumRisk int
}

func (c BudgetConfig) withDefaults() BudgetConfig {
	if c.Window <= 0 {
		c.Window = time.Hour
	}
	if c.BucketCount <= 0 {
		c.BucketCount = 6
	}
	if c.MaxHighRisk <= 0 {
		c.MaxHighRisk = 20
	}
	if c.MaxMediumRisk <= 0 {
		c.MaxMediumRisk = 200
	}
	return c
}

// ErrBudgetExhausted reports a grade whose window budget is spent.
var ErrBudgetExhausted = budgetExhaustedError{}

type budgetExhaustedError struct{}

func (budgetExhaustedError) Error() string {
	return "governance: operation budget exhausted for this window"
}

// BudgetOption configures a budget manager at construction.
type BudgetOption func(*BudgetManager)

// WithBudgetClock injects the clock the manager reads its window position from.
func WithBudgetClock(now func() time.Time) BudgetOption {
	return func(b *BudgetManager) {
		if now != nil {
			b.now = now
		}
	}
}

// BudgetManager counts high-grade and medium-grade operations over rolling buckets.
type BudgetManager struct {
	cfg BudgetConfig
	now func() time.Time

	mu      sync.Mutex
	epoch   int64
	buckets map[RiskLevel][]int64
}

// NewBudgetManager builds one budget gate over the configuration and clock.
func NewBudgetManager(cfg BudgetConfig, opts ...BudgetOption) *BudgetManager {
	b := &BudgetManager{
		cfg:     cfg.withDefaults(),
		now:     time.Now,
		buckets: make(map[RiskLevel][]int64),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(b)
		}
	}
	b.epoch = b.now().Unix()
	b.ensureBucketsLocked()
	return b
}

// Now reports the wall-clock instant read by the budget manager.
func (b *BudgetManager) Now() time.Time {
	if b == nil || b.now == nil {
		return time.Now()
	}
	return b.now()
}

// CheckWithPending reports whether the window budget has capacity for level
// after accounting for pending in-flight admissions, without incrementing usage.
func (b *BudgetManager) CheckWithPending(level RiskLevel, pending int64) error {
	if b == nil || (level != RiskHigh && level != RiskMedium) {
		return nil
	}
	if pending < 0 {
		pending = 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.rollLocked(b.Now())

	limit := b.cfg.MaxMediumRisk
	if level == RiskHigh {
		limit = b.cfg.MaxHighRisk
	}
	var total int64
	for _, c := range b.buckets[level] {
		total += c
	}
	if total+pending >= int64(limit) {
		return ErrBudgetExhausted
	}
	return nil
}

// AdmitAt records one operation of the given grade into the bucket covering at when at lies inside the active window.
func (b *BudgetManager) AdmitAt(level RiskLevel, at time.Time) bool {
	if b == nil || (level != RiskHigh && level != RiskMedium) {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.Now()
	b.rollLocked(now)
	idx, ok := b.bucketIndexLocked(now, at)
	if !ok {
		return false
	}
	b.buckets[level][idx]++
	return true
}

// UpgradeAt moves one counted operation from a lower grade to a higher grade at at when at lies inside the active window.
func (b *BudgetManager) UpgradeAt(from, to RiskLevel, at time.Time) bool {
	if b == nil || (to != RiskHigh && to != RiskMedium) {
		return false
	}
	if from != "" && from.Rank() >= to.Rank() {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.Now()
	b.rollLocked(now)
	idx, ok := b.bucketIndexLocked(now, at)
	if !ok {
		return false
	}
	targetIdx := idx
	if from == RiskHigh || from == RiskMedium {
		bs := b.buckets[from]
		if bs[idx] > 0 {
			bs[idx]--
		} else {
			found := -1
			for j := idx - 1; j >= 0; j-- {
				if bs[j] > 0 {
					found = j
					break
				}
			}
			if found < 0 {
				for j := idx + 1; j < len(bs); j++ {
					if bs[j] > 0 {
						found = j
						break
					}
				}
			}
			if found >= 0 {
				bs[found]--
				targetIdx = found
			}
		}
	}
	b.buckets[to][targetIdx]++
	return true
}

func (b *BudgetManager) rollLocked(now time.Time) {
	nowUnix := now.Unix()
	bucketSecs := b.bucketSeconds()
	elapsed := nowUnix - b.epoch
	if elapsed < 0 {
		b.epoch = nowUnix
		elapsed = 0
	}
	advanced := int(elapsed / bucketSecs)
	if advanced == 0 {
		b.ensureBucketsLocked()
		return
	}
	if advanced >= b.cfg.BucketCount {
		b.epoch = nowUnix
		b.buckets = make(map[RiskLevel][]int64)
		b.ensureBucketsLocked()
		return
	}
	b.epoch += int64(advanced) * bucketSecs
	b.ensureBucketsLocked()
	for _, level := range []RiskLevel{RiskHigh, RiskMedium} {
		bs := b.buckets[level]
		shifted := make([]int64, b.cfg.BucketCount)
		copy(shifted, bs[advanced:])
		b.buckets[level] = shifted
	}
}

func (b *BudgetManager) bucketSeconds() int64 {
	s := int64((b.cfg.Window / time.Duration(b.cfg.BucketCount)).Seconds())
	if s <= 0 {
		s = 1
	}
	return s
}

func (b *BudgetManager) bucketDuration() time.Duration {
	return time.Duration(b.bucketSeconds()) * time.Second
}

func (b *BudgetManager) currentBucketLocked() int {
	return b.cfg.BucketCount - 1
}

func (b *BudgetManager) bucketIndexLocked(now, at time.Time) (int, bool) {
	if at.IsZero() {
		return b.currentBucketLocked(), true
	}
	if at.Before(now.Add(-b.cfg.Window)) {
		return -1, false
	}
	if !at.Before(now) {
		return b.currentBucketLocked(), true
	}
	age := now.Sub(at)
	bucketsBack := int(age / b.bucketDuration())
	idx := b.currentBucketLocked() - bucketsBack
	if idx < 0 {
		idx = 0
	}
	return idx, true
}

func (b *BudgetManager) ensureBucketsLocked() {
	for _, level := range []RiskLevel{RiskHigh, RiskMedium} {
		if len(b.buckets[level]) != b.cfg.BucketCount {
			bs := make([]int64, b.cfg.BucketCount)
			copy(bs, b.buckets[level])
			b.buckets[level] = bs
		}
	}
}

// budgetSnapshot is the persisted JSON form of one budget window.
type budgetSnapshot struct {
	Epoch   int64              `json:"epoch"`
	Buckets map[string][]int64 `json:"buckets"`
}

func emptyBudgetSnapshot() budgetSnapshot {
	return budgetSnapshot{
		Epoch: 0,
		Buckets: map[string][]int64{
			"high":   {},
			"medium": {},
		},
	}
}

func (b *BudgetManager) snapshot() budgetSnapshot {
	if b == nil {
		return emptyBudgetSnapshot()
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.rollLocked(b.Now())
	return budgetSnapshot{
		Epoch: b.epoch,
		Buckets: map[string][]int64{
			"high":   append([]int64(nil), b.buckets[RiskHigh]...),
			"medium": append([]int64(nil), b.buckets[RiskMedium]...),
		},
	}
}

func validateBudgetSnapshot(snap budgetSnapshot, bucketCount int) error {
	if snap.Epoch < 0 {
		return fmt.Errorf("governance: negative budget epoch %d", snap.Epoch)
	}
	for key, counts := range snap.Buckets {
		if key != "high" && key != "medium" {
			return fmt.Errorf("governance: unknown budget bucket %q", key)
		}
		if bucketCount > 0 && len(counts) > 0 && len(counts) != bucketCount {
			return fmt.Errorf("governance: budget bucket %q carries %d entries, want %d", key, len(counts), bucketCount)
		}
		for _, count := range counts {
			if count < 0 {
				return fmt.Errorf("governance: budget bucket %q carries negative count %d", key, count)
			}
		}
	}
	return nil
}

func (b *BudgetManager) restoreSnapshot(snap budgetSnapshot) error {
	if err := validateBudgetSnapshot(snap, b.cfg.BucketCount); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.epoch = snap.Epoch
	b.buckets = make(map[RiskLevel][]int64)
	for _, level := range []RiskLevel{RiskHigh, RiskMedium} {
		counts := snap.Buckets[string(level)]
		bs := make([]int64, b.cfg.BucketCount)
		copy(bs, counts)
		b.buckets[level] = bs
	}
	if b.epoch == 0 {
		b.epoch = b.now().Unix()
	}
	return nil
}
