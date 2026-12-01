package ledger

import (
	"errors"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var (
	txnTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "ledge_transactions_total", Help: "Money movements by type and result.",
	}, []string{"type", "result"})
	txnDuration = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "ledge_db_transaction_duration_seconds",
		Help:    "Wall time of the DB transaction for a money movement.",
		Buckets: prometheus.ExponentialBuckets(0.0005, 2, 14),
	}, []string{"type"})
	idemReplays = promauto.NewCounter(prometheus.CounterOpts{
		Name: "ledge_idempotency_replays_total", Help: "Requests answered from a stored idempotent response.",
	})
	reconMismatches = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "ledge_reconciliation_mismatches", Help: "Discrepancies found by the last reconciliation run.",
	})
)

func observeMove(typ string, start time.Time, replayed bool, err error) {
	txnDuration.WithLabelValues(typ).Observe(time.Since(start).Seconds())
	var be *Error
	switch {
	case replayed:
		idemReplays.Inc()
		txnTotal.WithLabelValues(typ, "replayed").Inc()
	case err == nil:
		txnTotal.WithLabelValues(typ, "success").Inc()
	case errors.As(err, &be):
		txnTotal.WithLabelValues(typ, "rejected").Inc()
	default:
		txnTotal.WithLabelValues(typ, "error").Inc()
	}
}

func recordReconciliation(r Report) {
	n := len(r.UnbalancedTransactions) + len(r.TransactionsWithoutEntries) +
		len(r.AmountMismatches) + len(r.DuplicateEntries)
	for _, a := range r.Accounts {
		if a.Status != "MATCH" {
			n++
		}
	}
	reconMismatches.Set(float64(n))
}
