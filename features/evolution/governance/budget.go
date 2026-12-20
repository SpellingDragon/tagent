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

// Check reports whether the window budget currently has capacity for level without incrementing usage.
func (b *BudgetManager) Check(level RiskLevel) error {
	if b == nil || (level != RiskHigh && level != RiskMedium) {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.rollLocked()

	limit := b.cfg.MaxMediumRisk
	if level == RiskHigh {
		limit = b.cfg.MaxHighRisk
	}
	var total int64
	for _, c := range b.buckets[level] {
		total += c
	}
	if total >= int64(limit) {
		return ErrBudgetExhausted
	}
	return nil
}

// Admit rules on one operation of the given grade and counts it when admitted.
func (b *BudgetManager) Admit(level RiskLevel) error {
	if b == nil || (level != RiskHigh && level != RiskMedium) {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.rollLocked()

	limit := b.cfg.MaxMediumRisk
	if level == RiskHigh {
		limit = b.cfg.MaxHighRisk
	}
	var total int64
	for _, c := range b.buckets[level] {
		total += c
	}
	if total >= int64(limit) {
		return ErrBudgetExhausted
	}
	idx := b.currentBucketLocked()
	b.buckets[level][idx]++
	return nil
}

// Usage reports how much of the window budget the given grade spent.
func (b *BudgetManager) Usage(level RiskLevel) int64 {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.rollLocked()
	var total int64
	for _, c := range b.buckets[level] {
		total += c
	}
	return total
}

func (b *BudgetManager) rollLocked() {
	now := b.now().Unix()
	bucketSecs := b.bucketSeconds()
	elapsed := now - b.epoch
	if elapsed < 0 {
		b.epoch = now
		elapsed = 0
	}
	advanced := int(elapsed / bucketSecs)
	if advanced == 0 {
		b.ensureBucketsLocked()
		return
	}
	if advanced >= b.cfg.BucketCount {
		b.epoch = now
		b.buckets = make(map[RiskLevel][]int64)
		b.ensureBucketsLocked()
		return
	}
	b.epoch += int64(advanced) * bucketSecs
	for _, level := range []RiskLevel{RiskHigh, RiskMedium} {
		bs := b.buckets[level]
		shifted := make([]int64, b.cfg.BucketCount)
		copy(shifted, bs[advanced:])
		b.buckets[level] = shifted
	}
	b.ensureBucketsLocked()
}

func (b *BudgetManager) bucketSeconds() int64 {
	s := int64((b.cfg.Window / time.Duration(b.cfg.BucketCount)).Seconds())
	if s <= 0 {
		s = 1
	}
	return s
}

func (b *BudgetManager) currentBucketLocked() int {
	bucketSecs := b.bucketSeconds()
	idx := int((b.now().Unix() - b.epoch) / bucketSecs)
	if idx < 0 {
		idx = 0
	}
	if idx >= b.cfg.BucketCount {
		idx = b.cfg.BucketCount - 1
	}
	return idx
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
	b.rollLocked()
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
