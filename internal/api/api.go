// Package api is the Gin HTTP layer: routing, validation, envelopes, metrics.
package api

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	_ "net/http/pprof" // registers /debug/pprof on DefaultServeMux
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"ledge/internal/ledger"
)

// ui is the console served at "/" (index.html) and "/ui/*" (assets).
//
//go:embed ui
var ui embed.FS

type handler struct{ svc *ledger.Service }

// NewRouter wires every route onto a fresh Gin engine.
func NewRouter(svc *ledger.Service) http.Handler {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	m := newMetrics(svc)
	r.Use(gin.CustomRecovery(func(c *gin.Context, rec any) {
		slog.Error("panic", "request_id", c.GetString("request_id"), "panic", fmt.Sprint(rec))
		fail(c, http.StatusInternalServerError, "INTERNAL_ERROR", "internal error")
	}), requestID(), m.observe())
	r.HandleMethodNotAllowed = true
	r.NoRoute(func(c *gin.Context) { fail(c, http.StatusNotFound, "NOT_FOUND", "route not found") })
	r.NoMethod(func(c *gin.Context) { fail(c, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed") })

	h := handler{svc}
	index, _ := ui.ReadFile("ui/index.html") // FileFromFS would redirect */index.html to ./
	r.GET("/", func(c *gin.Context) { c.Data(http.StatusOK, "text/html; charset=utf-8", index) })
	r.GET("/ui/:file", func(c *gin.Context) {
		c.Header("Cache-Control", "no-cache") // embedded files carry no mtime, so force revalidation
		c.FileFromFS("ui/"+c.Param("file"), http.FS(ui))
	})
	r.GET("/health", h.health)
	r.GET("/metrics", gin.WrapH(m.handler()))
	r.Any("/debug/pprof/*any", gin.WrapH(http.DefaultServeMux))

	v1 := r.Group("/api/v1")
	v1.POST("/accounts", h.createAccount)
	v1.GET("/accounts", h.listAccounts)
	v1.GET("/accounts/:id", h.getAccount)
	v1.GET("/accounts/:id/balance", h.getBalance)
	v1.PATCH("/accounts/:id/status", h.setStatus)
	v1.GET("/accounts/:id/ledger", h.accountLedger)
	v1.POST("/transactions/deposit", h.move(ledger.TypeDeposit))
	v1.POST("/transactions/withdraw", h.move(ledger.TypeWithdrawal))
	v1.POST("/transactions/transfer", h.move(ledger.TypeTransfer))
	v1.GET("/transactions", h.listTransactions)
	v1.GET("/transactions/:id", h.getTransaction)
	v1.GET("/transactions/:id/ledger", h.transactionLedger)
	v1.GET("/ledger/reconciliation", h.reconcile)
	return r
}

func requestID() gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.GetHeader("X-Request-ID")
		if id == "" || len(id) > 128 {
			id = strconv.FormatInt(time.Now().UnixNano(), 36) + strconv.FormatUint(uint64(reqSeq.Add(1)), 36)
		}
		c.Set("request_id", id)
		c.Header("X-Request-ID", id)
		c.Next()
	}
}

// ---- envelopes ----

func ok(c *gin.Context, status int, data any) {
	c.JSON(status, gin.H{"success": true, "data": data})
}

func fail(c *gin.Context, status int, code, msg string) {
	c.AbortWithStatusJSON(status, gin.H{"success": false, "error": gin.H{"code": code, "message": msg}})
}

var codeStatus = map[string]int{
	"VALIDATION_ERROR":         http.StatusBadRequest,
	"SAME_ACCOUNT":             http.StatusBadRequest,
	"IDEMPOTENCY_KEY_REQUIRED": http.StatusBadRequest,
	"ACCOUNT_NOT_FOUND":        http.StatusNotFound,
	"TRANSACTION_NOT_FOUND":    http.StatusNotFound,
	"IDEMPOTENCY_KEY_REUSED":   http.StatusConflict,
	"INSUFFICIENT_FUNDS":       http.StatusUnprocessableEntity,
	"ACCOUNT_INACTIVE":         http.StatusUnprocessableEntity,
}

func failErr(c *gin.Context, err error) {
	var be *ledger.Error
	if errors.As(err, &be) {
		if st, found := codeStatus[be.Code]; found {
			fail(c, st, be.Code, be.Message)
			return
		}
	}
	slog.Error("request failed", "request_id", c.GetString("request_id"), "path", c.FullPath(), "err", err)
	fail(c, http.StatusInternalServerError, "INTERNAL_ERROR", "internal error")
}

// bind decodes a JSON body strictly (unknown fields and trailing data rejected).
func bind(c *gin.Context, dst any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil || dec.More() {
		msg := "invalid JSON body"
		if err != nil {
			msg += ": " + err.Error()
		}
		fail(c, http.StatusBadRequest, "VALIDATION_ERROR", msg)
		return false
	}
	return true
}

func page(c *gin.Context) (ledger.Page, bool) {
	var p ledger.Page
	for _, q := range []struct {
		name string
		dst  *int
	}{{"limit", &p.Limit}, {"offset", &p.Offset}} {
		if v := c.Query(q.name); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				fail(c, http.StatusBadRequest, "VALIDATION_ERROR", q.name+" must be a non-negative integer")
				return p, false
			}
			*q.dst = n
		}
	}
	return p.Clamp(), true
}

func list[T any](c *gin.Context, items []T, p ledger.Page) {
	if items == nil {
		items = []T{}
	}
	ok(c, http.StatusOK, gin.H{"items": items, "limit": p.Limit, "offset": p.Offset})
}

// ---- handlers ----

func (h handler) health(c *gin.Context) {
	if err := h.svc.Ping(c.Request.Context()); err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"status": "unavailable"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}

func (h handler) createAccount(c *gin.Context) {
	var in struct {
		Name                string `json:"name"`
		InitialBalancePaise int64  `json:"initial_balance_paise"`
	}
	if !bind(c, &in) {
		return
	}
	a, err := h.svc.CreateAccount(c.Request.Context(), in.Name, in.InitialBalancePaise)
	if err != nil {
		failErr(c, err)
		return
	}
	ok(c, http.StatusCreated, a)
}

func (h handler) listAccounts(c *gin.Context) {
	p, valid := page(c)
	if !valid {
		return
	}
	status := c.Query("status")
	if status != "" && status != "ACTIVE" && status != "INACTIVE" {
		fail(c, http.StatusBadRequest, "VALIDATION_ERROR", "status must be ACTIVE or INACTIVE")
		return
	}
	items, err := h.svc.ListAccounts(c.Request.Context(), status, p)
	if err != nil {
		failErr(c, err)
		return
	}
	list(c, items, p)
}

func (h handler) getAccount(c *gin.Context) {
	a, err := h.svc.GetAccount(c.Request.Context(), c.Param("id"))
	if err != nil {
		failErr(c, err)
		return
	}
	ok(c, http.StatusOK, a)
}

func (h handler) getBalance(c *gin.Context) {
	a, err := h.svc.GetAccount(c.Request.Context(), c.Param("id"))
	if err != nil {
		failErr(c, err)
		return
	}
	ok(c, http.StatusOK, gin.H{"account_id": a.ID, "balance_paise": a.BalancePaise, "currency": a.Currency})
}

func (h handler) setStatus(c *gin.Context) {
	var in struct {
		Status string `json:"status"`
	}
	if !bind(c, &in) {
		return
	}
	a, err := h.svc.SetStatus(c.Request.Context(), c.Param("id"), in.Status)
	if err != nil {
		failErr(c, err)
		return
	}
	ok(c, http.StatusOK, a)
}

func (h handler) accountLedger(c *gin.Context) {
	p, valid := page(c)
	if !valid {
		return
	}
	items, err := h.svc.AccountEntries(c.Request.Context(), c.Param("id"), p)
	if err != nil {
		failErr(c, err)
		return
	}
	list(c, items, p)
}

func (h handler) move(typ string) gin.HandlerFunc {
	return func(c *gin.Context) {
		key := c.GetHeader("Idempotency-Key")
		if key == "" || len(key) > 255 {
			fail(c, http.StatusBadRequest, "IDEMPOTENCY_KEY_REQUIRED", "Idempotency-Key header (1-255 chars) is required")
			return
		}
		var in struct {
			AccountID     *string `json:"account_id"`
			FromAccountID *string `json:"from_account_id"`
			ToAccountID   *string `json:"to_account_id"`
			AmountPaise   int64   `json:"amount_paise"`
			Description   string  `json:"description"`
		}
		if !bind(c, &in) {
			return
		}
		m := ledger.Move{Type: typ, AmountPaise: in.AmountPaise, Description: in.Description}
		str := func(p *string) string {
			if p == nil {
				return ""
			}
			return *p
		}
		switch typ {
		case ledger.TypeDeposit:
			m.To = str(in.AccountID)
		case ledger.TypeWithdrawal:
			m.From = str(in.AccountID)
		case ledger.TypeTransfer:
			m.From, m.To = str(in.FromAccountID), str(in.ToAccountID)
		}
		if (typ == ledger.TypeTransfer) != (in.AccountID == nil) ||
			(typ != ledger.TypeTransfer && (in.FromAccountID != nil || in.ToAccountID != nil)) {
			fail(c, http.StatusBadRequest, "VALIDATION_ERROR", "use account_id for deposit/withdraw, from_account_id/to_account_id for transfer")
			return
		}
		t, replayed, err := h.svc.Execute(c.Request.Context(), m, key)
		if err != nil {
			failErr(c, err)
			return
		}
		if replayed {
			c.Header("Idempotent-Replayed", "true")
		}
		ok(c, http.StatusCreated, t)
	}
}

func (h handler) listTransactions(c *gin.Context) {
	p, valid := page(c)
	if !valid {
		return
	}
	f := ledger.TxnFilter{AccountID: c.Query("account_id"), Type: c.Query("type"), Page: p}
	switch f.Type {
	case "", ledger.TypeDeposit, ledger.TypeWithdrawal, ledger.TypeTransfer:
	default:
		fail(c, http.StatusBadRequest, "VALIDATION_ERROR", "type must be DEPOSIT, WITHDRAWAL or TRANSFER")
		return
	}
	switch c.DefaultQuery("sort", "desc") {
	case "asc":
		f.Asc = true
	case "desc":
	default:
		fail(c, http.StatusBadRequest, "VALIDATION_ERROR", "sort must be asc or desc")
		return
	}
	for _, q := range []struct {
		name string
		dst  **time.Time
	}{{"from", &f.From}, {"to", &f.To}} {
		if v := c.Query(q.name); v != "" {
			t, err := time.Parse(time.RFC3339Nano, v)
			if err != nil {
				fail(c, http.StatusBadRequest, "VALIDATION_ERROR", q.name+" must be an RFC3339 timestamp")
				return
			}
			*q.dst = &t
		}
	}
	items, err := h.svc.ListTransactions(c.Request.Context(), f)
	if err != nil {
		failErr(c, err)
		return
	}
	list(c, items, p)
}

func (h handler) getTransaction(c *gin.Context) {
	t, err := h.svc.GetTransaction(c.Request.Context(), c.Param("id"))
	if err != nil {
		failErr(c, err)
		return
	}
	ok(c, http.StatusOK, t)
}

func (h handler) transactionLedger(c *gin.Context) {
	entries, err := h.svc.TransactionEntries(c.Request.Context(), c.Param("id"))
	if err != nil {
		failErr(c, err)
		return
	}
	ok(c, http.StatusOK, gin.H{"items": entries})
}

func (h handler) reconcile(c *gin.Context) {
	r, err := h.svc.Reconcile(c.Request.Context())
	if err != nil {
		failErr(c, err)
		return
	}
	ok(c, http.StatusOK, r)
}
