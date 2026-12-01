package concurrency

import (
	"encoding/json"
	"math/rand/v2"
	"sync"
	"testing"

	tu "ledge/tests/testutil"
)

// burst runs n calls of f concurrently, released together, and returns their responses.
func burst(n int, f func(i int) *tu.Resp) []*tu.Resp {
	out := make([]*tu.Resp, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			out[i] = f(i)
		}()
	}
	close(start)
	wg.Wait()
	return out
}

func txnID(t *testing.T, r *tu.Resp) string {
	var env struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(r.Body, &env); err != nil {
		t.Errorf("decode: %v: %s", err, r.Body)
	}
	return env.Data.ID
}

func TestConcurrentSameIdempotencyKey(t *testing.T) {
	e := tu.Setup(t)
	a := e.CreateAccount("A", 0)
	key := tu.Key()
	rs := burst(20, func(int) *tu.Resp {
		return e.Do("POST", "/transactions/deposit", map[string]any{"account_id": a.ID, "amount_paise": 1_000}, "Idempotency-Key", key)
	})
	ids := map[string]bool{}
	replayed := 0
	for _, r := range rs {
		if r.Status != 201 {
			t.Errorf("status %d: %s", r.Status, r.Body)
			continue
		}
		ids[txnID(t, r)] = true
		if r.Header.Get("Idempotent-Replayed") == "true" {
			replayed++
		}
	}
	if len(ids) != 1 {
		t.Errorf("distinct txn ids = %d, want 1", len(ids))
	}
	if replayed != 19 {
		t.Errorf("replayed = %d, want 19", replayed)
	}
	if txns, _ := e.Counts(); txns != 1 {
		t.Errorf("transactions in DB = %d, want 1", txns)
	}
	if b := e.Balance(a.ID); b != 1_000 {
		t.Errorf("balance %d, want 1000", b)
	}
}

func TestConcurrentDoubleSpend(t *testing.T) {
	e := tu.Setup(t)
	a := e.CreateAccount("A", 1_000_000) // ₹10,000
	rs := burst(2, func(int) *tu.Resp { return e.Withdraw(a.ID, 800_000) }) // ₹8,000 each
	ok, insufficient := 0, 0
	for _, r := range rs {
		switch {
		case r.Status == 201:
			ok++
		case r.Status == 422 && r.Code() == "INSUFFICIENT_FUNDS":
			insufficient++
		default:
			t.Errorf("unexpected %d: %s", r.Status, r.Body)
		}
	}
	if ok != 1 || insufficient != 1 {
		t.Errorf("201s=%d 422s=%d, want 1/1", ok, insufficient)
	}
	if b := e.Balance(a.ID); b != 200_000 {
		t.Errorf("final balance %d, want 200000", b)
	}
}

func TestConcurrentMixedWithdrawalsNeverNegative(t *testing.T) {
	e := tu.Setup(t)
	const initial = 1_000_000
	a := e.CreateAccount("A", initial)
	amts := make([]int64, 100)
	for i := range amts {
		amts[i] = 1 + rand.Int64N(25_000) // expected sum ~1.25M > initial, so some must fail
	}
	rs := burst(100, func(i int) *tu.Resp { return e.Withdraw(a.ID, amts[i]) })
	var spent, successes int64
	for i, r := range rs {
		switch {
		case r.Status == 201:
			spent += amts[i]
			successes++
		case r.Status == 422 && r.Code() == "INSUFFICIENT_FUNDS":
		default:
			t.Errorf("unexpected %d: %s", r.Status, r.Body)
		}
	}
	b := e.Balance(a.ID)
	if b < 0 || b != initial-spent {
		t.Errorf("balance %d, want initial-spent = %d", b, initial-spent)
	}
	if n := e.Scalar(`SELECT count(*) FROM transactions WHERE type = 'WITHDRAWAL'`); n != successes {
		t.Errorf("withdrawal txns %d, successes %d", n, successes)
	}
	if r := e.Reconcile(); r.Status != "OK" {
		t.Errorf("reconciliation after burst: %+v", r)
	}
}

func TestConcurrentOppositeTransfersNoDeadlock(t *testing.T) {
	e := tu.Setup(t)
	a := e.CreateAccount("A", 1_000_000)
	b := e.CreateAccount("B", 1_000_000)
	rs := burst(100, func(i int) *tu.Resp {
		if i%2 == 0 {
			return e.Transfer(a.ID, b.ID, 100+int64(i))
		}
		return e.Transfer(b.ID, a.ID, 100+int64(i))
	})
	var netAtoB int64
	for i, r := range rs {
		if r.Status != 201 {
			t.Errorf("transfer %d: %d %s", i, r.Status, r.Body)
			continue
		}
		if i%2 == 0 {
			netAtoB += 100 + int64(i)
		} else {
			netAtoB -= 100 + int64(i)
		}
	}
	ba, bb := e.Balance(a.ID), e.Balance(b.ID)
	if ba+bb != 2_000_000 {
		t.Errorf("money not conserved: %d + %d", ba, bb)
	}
	if ba != 1_000_000-netAtoB {
		t.Errorf("A balance %d, want %d", ba, 1_000_000-netAtoB)
	}
	if n := e.Scalar(`SELECT count(*) FROM transactions WHERE type = 'TRANSFER'`); n != 100 {
		t.Errorf("transfer txns %d, want 100", n)
	}
	if r := e.Reconcile(); r.Status != "OK" {
		t.Errorf("reconciliation after transfers: %+v", r)
	}
}
