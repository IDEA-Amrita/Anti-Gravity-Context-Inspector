package transcript

import (
	"bytes"
	"container/list"
	"context"
	"errors"
)

// PayloadStats reports completed, supported validations. Bypassed oversized
// values count as misses. EstimatedEntryBytes is a planning allowance for keys,
// map slots, list links and entry structs, separate from retained payloads.
type PayloadStats struct {
	Entries                    int
	Bytes, EstimatedEntryBytes int64
	Hits, Misses, Evictions    uint64
}

// PayloadStats samples resolver-local counters without observing the filesystem.
func (r *Resolver) PayloadStats() PayloadStats {
	r.owner.mu.Lock()
	defer r.owner.mu.Unlock()
	c := &r.payloads
	if r.retired.Load() || r.owner.life.Err() != nil || c.epoch != r.owner.fullEpoch.Load() {
		c.clear()
	}
	n := len(c.byID)
	return PayloadStats{
		Entries:             n,
		Bytes:               c.bytes,
		EstimatedEntryBytes: int64(n) * 192,
		Hits:                c.hits, Misses: c.misses, Evictions: c.evictions,
	}
}

// One resolver owns one snapshot and one pair of paths. RecordID is the
// physical ordinal in that snapshot. Only the writer changes full generations;
// it drops the validated selections before changing generation or poisoning it.
// The owner lock protects the LRU and admission, never decoding or disk reads.
type payloadEntry struct {
	ordinal int
	status  RecordStatus
	index   int
	raw     []byte
}

type payloadLRU struct {
	byID                    map[int]*list.Element
	recent                  list.List
	bytes                   int64
	epoch                   uint64
	hits, misses, evictions uint64
}

func (l *payloadLRU) clear() {
	l.byID = nil
	l.recent.Init()
	l.bytes = 0
}

func (l *payloadLRU) remove(e *list.Element) {
	v := e.Value.(*payloadEntry)
	delete(l.byID, v.ordinal)
	l.bytes -= int64(len(v.raw))
	l.recent.Remove(e)
}

func (l *payloadLRU) find(id int, status RecordStatus) *payloadEntry {
	if e := l.byID[id]; e != nil {
		if v := e.Value.(*payloadEntry); v.status == status {
			return v
		}
	}
	return nil
}

func (l *payloadLRU) insert(v *payloadEntry, limits Limits) {
	if l.byID == nil {
		l.byID = make(map[int]*list.Element)
	}
	if old := l.byID[v.ordinal]; old != nil {
		l.remove(old)
	}
	size := int64(len(v.raw))
	for len(l.byID) >= limits.CacheEntries || l.bytes > limits.CacheBytes-size {
		l.remove(l.recent.Back())
		l.evictions++
	}
	l.byID[v.ordinal] = l.recent.PushFront(v)
	l.bytes += size
}

func (r *Resolver) discardPayloads() {
	r.owner.mu.Lock()
	r.payloads.clear()
	r.owner.mu.Unlock()
}

func (r *Resolver) cacheLookup(key requestKey, status RecordStatus) *payloadEntry {
	if r.owner.fullEpoch.Load() != key.hint {
		return nil
	}
	if r.payloads.epoch != key.hint {
		r.payloads.clear()
		r.payloads.epoch = key.hint
		return nil
	}
	return r.payloads.find(key.id, status)
}

// A compact cache hit reuses only the typed decode. The caller receives the
// independent, freshly read frame after the usual digest and EOF checks.
func (r *Resolver) compactHit(key requestKey, raw []byte) bool {
	r.owner.mu.Lock()
	v := r.cacheLookup(key, Compact)
	r.owner.mu.Unlock()
	return v != nil && bytes.Equal(v.raw, raw)
}

// lockWithInterest acquires r.owner.mu after checking subscriber contexts
// outside the snapshot lock. When seal is true, admission closes before
// caller contexts are inspected. On return, r.owner.mu is held.
func (r *Resolver) lockWithInterest(a *request, seal bool) {
	var cancelled map[*participant]struct{}
	for {
		r.owner.mu.Lock()
		if seal {
			a.sealed = true
		}
		if r.retired.Load() || r.owner.life.Err() != nil || a.ctx.Err() != nil || (a.writing && a.key.hint != r.owner.fullEpoch.Load()) {
			return
		}
		var pending []*participant
		for user := range a.users {
			if _, dead := cancelled[user]; !dead {
				pending = append(pending, user)
			}
		}
		if len(pending) == 0 {
			a.cancel()
			return
		}
		r.owner.mu.Unlock()
		var live *participant
		for _, user := range pending {
			if user.ctx.Err() == nil {
				live = user
				break
			}
			if cancelled == nil {
				cancelled = make(map[*participant]struct{}, len(pending))
			}
			cancelled[user] = struct{}{}
		}
		if live != nil {
			r.owner.mu.Lock()
			if seal {
				a.sealed = true
			}
			if _, stillPresent := a.users[live]; stillPresent {
				return
			}
			r.owner.mu.Unlock()
		}
	}
}

// Session, compact seals and paths are fixed at open. A full observation
// divides otherwise identical in-flight selections into separate cohorts.
type requestKey struct {
	id   int
	hint uint64
}

const (
	maxResolverWorkers = 8
	maxGroupSize       = 256
)

type participant struct{ ctx context.Context }

type request struct {
	key     requestKey
	ctx     context.Context
	cancel  context.CancelFunc
	done    chan struct{}
	users   map[*participant]struct{}
	sealed  bool
	joined  bool
	writing bool
	index   int
	hit     bool
	result  RecordResult
	err     error
}

// Bound worker count independently of the number of goroutines calling Resolve.
// Waiting for an admission slot does not allocate a frame, descriptor or worker.
func (r *Resolver) join(ctx context.Context, s StepMetadata) (RecordResult, error) {
	user := &participant{ctx}
	for {
		if e := r.check(ctx); e != nil {
			return RecordResult{}, e
		}
		r.owner.mu.Lock()
		if r.retired.Load() || r.owner.life.Err() != nil {
			r.owner.mu.Unlock()
			return RecordResult{}, r.check(ctx)
		}
		hint := r.owner.fullEpoch.Load()
		key := requestKey{s.RecordID, hint}
		a := r.active[key]
		var wait chan struct{}
		if a == nil && len(r.active) < min(r.limits.Reads, maxResolverWorkers) {
			task, cancel := context.WithCancel(r.life)
			a = &request{ctx: task, cancel: cancel, key: key, done: make(chan struct{}), users: map[*participant]struct{}{user: {}}}
			r.active[key] = a
			r.owner.mu.Unlock()
			go r.runRequest(a, s)
			return r.await(user, a)
		}
		if a != nil {
			if !a.sealed && len(a.users) != 0 && len(a.users) < maxGroupSize {
				a.joined = true
				a.users[user] = struct{}{}
				r.owner.mu.Unlock()
				return r.await(user, a)
			}
			wait = a.done
		} else {
			if r.space == nil {
				r.space = make(chan struct{})
			}
			wait = r.space
		}
		r.owner.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return RecordResult{}, r.check(ctx)
		case <-r.owner.life.Done():
			return RecordResult{}, ErrRetired
		case <-r.life.Done():
			return RecordResult{}, ErrRetired
		}
	}
}

// Stop admitting consumers before final observation. Joined requests share
// decoding but must all be covered by the final physical reads.
func (r *Resolver) closeGroup(a *request) bool {
	r.owner.mu.Lock()
	defer r.owner.mu.Unlock()
	a.sealed = true
	return a.joined
}

func (r *Resolver) await(user *participant, a *request) (RecordResult, error) {
	ctx := user.ctx
	select {
	case <-a.done:
	case <-ctx.Done():
		r.owner.mu.Lock()
		delete(a.users, user)
		last := len(a.users) == 0
		if last {
			a.cancel()
		}
		r.owner.mu.Unlock()
		if !last {
			return RecordResult{}, r.check(ctx)
		}
		// Drain the last worker so simultaneous stale and filesystem failures
		// retain their causes and a retry cannot join abandoned work.
		<-a.done
	}
	if e := r.check(ctx); e != nil {
		if candidateFailure(a.err) {
			return RecordResult{}, e
		}
		return RecordResult{}, errors.Join(a.err, e)
	}
	if a.err != nil {
		if a.writing && a.key.hint != r.owner.fullEpoch.Load() && candidateFailure(a.err) {
			return RecordResult{}, ErrFullSnapshotStale
		}
		return RecordResult{}, a.err
	}
	p := a.result
	// An unshared read already owns its frame. A hit on the full path
	// instead borrows the immutable cached payload.
	if a.joined || a.hit && p.Status == VerifiedFull {
		p.Raw = bytes.Clone(p.Raw)
	}
	if e := r.check(ctx); e != nil {
		return RecordResult{}, e
	}
	if a.writing && a.key.hint != r.owner.fullEpoch.Load() {
		return RecordResult{}, ErrFullSnapshotStale
	}
	return p, nil
}

// Generation conclusions cannot accompany a stale or cancelled result.
func candidateFailure(err error) bool {
	return err == ErrFullMatchMissing ||
		err == ErrFullMatchAmbiguous ||
		err == ErrFullIndexIncomplete ||
		err == ErrFullFieldMissing ||
		err == ErrFullFieldTruncated ||
		errors.Is(err, ErrFullFieldType) ||
		err == ErrUnsupportedSelectionField
}

var errWorkerTerminated = errors.New("transcript worker terminated unexpectedly")

func (r *Resolver) runRequest(a *request, s StepMetadata) {
	completed := false
	var err error
	defer func() {
		if !completed {
			r.owner.mu.Lock()
			finalErr := r.finalizeErrorLocked(a, err)
			if finalErr == nil || candidateFailure(finalErr) {
				finalErr = errWorkerTerminated
			} else {
				finalErr = errors.Join(finalErr, errWorkerTerminated)
			}
			r.finishRequestLocked(a, finalErr)
			r.owner.mu.Unlock()
		}
		if a.writing {
			<-r.writer
		}
		a.cancel()
	}()
	stop := context.AfterFunc(r.owner.life, a.cancel)
	defer stop()
	var result RecordResult
	result, err = r.readRecord(a.ctx, s, a)

	var entry *payloadEntry
	if err == nil && result.Fallback == nil && !a.hit && r.limits.CacheEntries > 0 && int64(len(result.Raw)) <= r.limits.CacheBytes {
		buf := make([]byte, len(result.Raw))
		copy(buf, result.Raw)
		entry = &payloadEntry{s.RecordID, result.Status, a.index, buf}
	}
	// A caller may have cancelled from a validation checkpoint before
	// its waiting goroutine could run. Check interest synchronously at commit
	// without invoking caller context methods while holding r.owner.mu.
	r.lockWithInterest(a, true)
	defer r.owner.mu.Unlock()
	err = r.finalizeErrorLocked(a, err)
	if err == nil {
		a.result = result
		if result.Fallback == nil && a.key.hint == r.owner.fullEpoch.Load() {
			if a.hit {
				r.payloads.hits++
				if el := r.payloads.byID[s.RecordID]; el != nil {
					r.payloads.recent.MoveToFront(el)
				}
			} else {
				r.payloads.misses++
				if entry != nil {
					r.payloads.epoch = a.key.hint
					r.payloads.insert(entry, r.limits)
				}
			}
		}
	}
	r.finishRequestLocked(a, err)
	completed = true
}

// finalizeErrorLocked applies internal lifecycle checks, observation-epoch
// validation, candidate-error suppression, and cache invalidation while
// holding r.owner.mu. Caller-controlled contexts are never inspected here.
func (r *Resolver) finalizeErrorLocked(a *request, err error) error {
	if e := r.check(a.ctx); e != nil {
		if candidateFailure(err) {
			err = e
		} else {
			err = errors.Join(err, e)
		}
	}
	if a.writing && a.key.hint != r.owner.fullEpoch.Load() {
		if candidateFailure(err) {
			err = nil
		}
		err = errors.Join(ErrFullSnapshotStale, err)
	}
	if errors.Is(err, ErrCompactSnapshotChanged) || errors.Is(err, ErrFullSnapshotStale) {
		r.payloads.clear()
	}
	return err
}

// finishRequestLocked records the terminal error, removes the active entry
// only if a still owns a.key, closes a.done once, and wakes capacity waiters.
func (r *Resolver) finishRequestLocked(a *request, err error) {
	a.err = err
	if r.active[a.key] == a {
		delete(r.active, a.key)
	}
	close(a.done)
	if r.space != nil {
		close(r.space)
		r.space = nil
	}
}
