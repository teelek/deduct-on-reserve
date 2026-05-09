package handlers

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/mm-fund/poc-redis/redis"
	goredis "github.com/redis/go-redis/v9"
	"github.com/shopspring/decimal"
)

// PoCAPIResponse wraps payloads for JSON responses.
type PoCAPIResponse struct {
	Code    int         `json:"code"`
	Message string      `json:"message"`
	Data    interface{} `json:"data,omitempty"`
}

type reserveBody struct {
	TransactionNo     string          `json:"transactionNo" binding:"required"`
	TransactionType   string          `json:"transactionType" binding:"required"`
	Unit              decimal.Decimal `json:"unit" binding:"required"`
}

type confirmBody struct {
	ReservedID    string `json:"reservedId" binding:"required"`
	TransactionNo string `json:"transactionNo" binding:"required"`
}

type cancelBody struct {
	ReservedID string `json:"reservedId" binding:"required"`
}

type reserveData struct {
	TransactionNo     string  `json:"transactionNo"`
	TransactionType   string  `json:"transactionType"`
	Unit              float64 `json:"unit"`
	ReservedID        string  `json:"reservedId"`
	ExpireAt          string  `json:"expireAt"`
}

// FundHandlers serves fund reservation endpoints.
type FundHandlers struct {
	Redis *redis.Client
}

func NewFundHandlers(c *redis.Client) *FundHandlers {
	return &FundHandlers{Redis: c}
}

func (h *FundHandlers) Reserve(c *gin.Context) {
	fundCode := c.Param("fund_code")
	if fundCode == "" {
		c.JSON(http.StatusBadRequest, PoCAPIResponse{Code: 400, Message: "fund_code required"})
		return
	}

	var body reserveBody
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, PoCAPIResponse{Code: 400, Message: err.Error()})
		return
	}

	unit := body.Unit.Round(4)
	if unit.LessThanOrEqual(decimal.Zero) {
		c.JSON(http.StatusBadRequest, PoCAPIResponse{Code: 400, Message: "unit must be positive"})
		return
	}

	scaled, err := decimalToScaledInt(unit)
	if err != nil {
		c.JSON(http.StatusBadRequest, PoCAPIResponse{Code: 400, Message: err.Error()})
		return
	}

	reservedID := uuid.NewString()
	ctx := c.Request.Context()

	keys := []string{
		redis.InvKey(fundCode),
		redis.LockKey(body.TransactionNo),
		redis.ResvKey(reservedID),
		redis.RollbackKey(reservedID),
	}
	resTTL := h.Redis.ReserveTTL()
	rbTTL := resTTL + h.Redis.RollbackTTLBuffer()

	raw, err := h.Redis.EvalReserve(ctx, keys,
		strconv.FormatInt(scaled, 10),
		reservedID,
		fundCode,
		body.TransactionNo,
		body.TransactionType,
		strconv.Itoa(resTTL),
		strconv.Itoa(rbTTL),
	).Result()
	if err != nil {
		c.JSON(http.StatusInternalServerError, PoCAPIResponse{Code: 500, Message: err.Error()})
		return
	}

	arr, ok := raw.([]interface{})
	if !ok || len(arr) < 2 {
		c.JSON(http.StatusInternalServerError, PoCAPIResponse{Code: 500, Message: "unexpected redis reply"})
		return
	}

	code, err := toInt64(arr[0])
	if err != nil {
		c.JSON(http.StatusInternalServerError, PoCAPIResponse{Code: 500, Message: "bad status from script"})
		return
	}

	switch code {
	case 0:
		c.JSON(http.StatusConflict, PoCAPIResponse{
			Code:    409,
			Message: "insufficient inventory",
			Data: map[string]string{"availableScaled": fmt.Sprint(arr[1])},
		})
		return
	case 2:
		existingID := fmt.Sprint(arr[1])
		data, err := h.buildReserveDataFromHash(ctx, existingID)
		if err != nil {
			c.JSON(http.StatusConflict, PoCAPIResponse{Code: 409, Message: "idempotency lock present but reservation missing"})
			return
		}
		c.JSON(http.StatusOK, PoCAPIResponse{Code: 200, Message: "success", Data: data})
		return
	case 1:
		expireAt := time.Now().UTC().Add(time.Duration(h.Redis.ReserveTTL()) * time.Second)
		funit, _ := unit.Float64()
		c.JSON(http.StatusOK, PoCAPIResponse{
			Code:    200,
			Message: "success",
			Data: reserveData{
				TransactionNo:     body.TransactionNo,
				TransactionType:   body.TransactionType,
				Unit:              funit,
				ReservedID:        reservedID,
				ExpireAt:          expireAt.Format(time.RFC3339),
			},
		})
		return
	default:
		c.JSON(http.StatusInternalServerError, PoCAPIResponse{Code: 500, Message: "unknown reserve outcome"})
	}
}

func (h *FundHandlers) buildReserveDataFromHash(ctx context.Context, reservedID string) (*reserveData, error) {
	key := redis.ResvKey(reservedID)
	m, err := h.Redis.RDB.HGetAll(ctx, key).Result()
	if err != nil {
		return nil, err
	}
	if len(m) == 0 {
		return nil, fmt.Errorf("missing reservation")
	}
	scaledStr := m["scaledUnits"]
	scaled, err := strconv.ParseInt(scaledStr, 10, 64)
	if err != nil {
		return nil, err
	}
	u := scaledIntToDecimal(scaled)
	funit, _ := u.Float64()
	ttl := h.Redis.RDB.TTL(ctx, key).Val()
	expireAt := time.Now().UTC().Add(ttl)
	return &reserveData{
		TransactionNo:     m["transactionNo"],
		TransactionType:   m["transactionType"],
		Unit:              funit,
		ReservedID:        reservedID,
		ExpireAt:          expireAt.Format(time.RFC3339),
	}, nil
}

func (h *FundHandlers) Confirm(c *gin.Context) {
	var body confirmBody
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, PoCAPIResponse{Code: 400, Message: err.Error()})
		return
	}
	ctx := c.Request.Context()
	key := redis.ResvKey(body.ReservedID)
	m, err := h.Redis.RDB.HGetAll(ctx, key).Result()
	if err != nil {
		c.JSON(http.StatusInternalServerError, PoCAPIResponse{Code: 500, Message: err.Error()})
		return
	}
	if len(m) == 0 {
		c.JSON(http.StatusNotFound, PoCAPIResponse{Code: 404, Message: "reservation not found"})
		return
	}
	if m["transactionNo"] != body.TransactionNo {
		c.JSON(http.StatusBadRequest, PoCAPIResponse{Code: 400, Message: "transactionNo mismatch"})
		return
	}

	pipe := h.Redis.RDB.Pipeline()
	pipe.Del(ctx, key)
	pipe.Del(ctx, redis.LockKey(body.TransactionNo))
	pipe.Del(ctx, redis.RollbackKey(body.ReservedID))
	if _, err := pipe.Exec(ctx); err != nil {
		c.JSON(http.StatusInternalServerError, PoCAPIResponse{Code: 500, Message: err.Error()})
		return
	}
	c.JSON(http.StatusOK, PoCAPIResponse{Code: 200, Message: "success"})
}

func (h *FundHandlers) Cancel(c *gin.Context) {
	var body cancelBody
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, PoCAPIResponse{Code: 400, Message: err.Error()})
		return
	}
	ctx := c.Request.Context()
	key := redis.ResvKey(body.ReservedID)
	m, err := h.Redis.RDB.HGetAll(ctx, key).Result()
	if err != nil {
		c.JSON(http.StatusInternalServerError, PoCAPIResponse{Code: 500, Message: err.Error()})
		return
	}
	if len(m) == 0 {
		c.JSON(http.StatusNotFound, PoCAPIResponse{Code: 404, Message: "reservation not found"})
		return
	}

	scaled, err := strconv.ParseInt(m["scaledUnits"], 10, 64)
	if err != nil {
		c.JSON(http.StatusInternalServerError, PoCAPIResponse{Code: 500, Message: "invalid scaledUnits"})
		return
	}
	fundCode := m["fundCode"]
	txn := m["transactionNo"]

	pipe := h.Redis.RDB.Pipeline()
	pipe.IncrBy(ctx, redis.InvKey(fundCode), scaled)
	pipe.Del(ctx, key)
	pipe.Del(ctx, redis.LockKey(txn))
	pipe.Del(ctx, redis.RollbackKey(body.ReservedID))
	if _, err := pipe.Exec(ctx); err != nil {
		c.JSON(http.StatusInternalServerError, PoCAPIResponse{Code: 500, Message: err.Error()})
		return
	}
	c.JSON(http.StatusOK, PoCAPIResponse{Code: 200, Message: "success"})
}

// PendingReservation is one live reservation hash from Redis (SCAN fund:resv:*).
type PendingReservation struct {
	ReservedID      string  `json:"reservedId"`
	FundCode        string  `json:"fundCode"`
	TransactionNo   string  `json:"transactionNo"`
	TransactionType string  `json:"transactionType"`
	ScaledUnits     string  `json:"scaledUnits"`
	Unit            float64 `json:"unit"`
	TTLSeconds      int64   `json:"ttlSeconds"`
}

// ListPendingReservations scans fund:resv:* and returns hash fields for the demo transaction panel.
func (h *FundHandlers) ListPendingReservations(c *gin.Context) {
	fundFilter := strings.TrimSpace(c.Query("fundCode"))
	ctx := c.Request.Context()

	const prefix = "fund:resv:"
	var cursor uint64
	items := make([]PendingReservation, 0, 16)

	for {
		keys, next, err := h.Redis.RDB.Scan(ctx, cursor, "fund:resv:*", 80).Result()
		if err != nil {
			c.JSON(http.StatusInternalServerError, PoCAPIResponse{Code: 500, Message: err.Error()})
			return
		}
		for _, key := range keys {
			m, err := h.Redis.RDB.HGetAll(ctx, key).Result()
			if err != nil || len(m) == 0 {
				continue
			}
			if fundFilter != "" && m["fundCode"] != fundFilter {
				continue
			}
			reservedID := strings.TrimPrefix(key, prefix)
			scaled, err := strconv.ParseInt(m["scaledUnits"], 10, 64)
			if err != nil {
				continue
			}
			u := scaledIntToDecimal(scaled)
			fu, _ := u.Float64()
			ttlSec, err := h.Redis.RDB.Do(ctx, "TTL", key).Int64()
			if err != nil {
				ttlSec = -2
			}
			items = append(items, PendingReservation{
				ReservedID:      reservedID,
				FundCode:        m["fundCode"],
				TransactionNo:   m["transactionNo"],
				TransactionType: m["transactionType"],
				ScaledUnits:     m["scaledUnits"],
				Unit:            fu,
				TTLSeconds:      ttlSec,
			})
		}
		cursor = next
		if cursor == 0 {
			break
		}
	}

	sort.Slice(items, func(i, j int) bool {
		if items[i].FundCode != items[j].FundCode {
			return items[i].FundCode < items[j].FundCode
		}
		return items[i].TransactionNo < items[j].TransactionNo
	})

	c.JSON(http.StatusOK, PoCAPIResponse{
		Code:    200,
		Message: "success",
		Data: gin.H{
			"items": items,
			"count": len(items),
		},
	})
}

// Inventory returns scaled inventory and human-readable units for a fund (demo / observability).
func (h *FundHandlers) Inventory(c *gin.Context) {
	fundCode := c.Param("fund_code")
	if fundCode == "" {
		c.JSON(http.StatusBadRequest, PoCAPIResponse{Code: 400, Message: "fund_code required"})
		return
	}
	ctx := c.Request.Context()
	key := redis.InvKey(fundCode)
	s, err := h.Redis.RDB.Get(ctx, key).Result()
	if err == goredis.Nil {
		z, _ := decimal.Zero.Float64()
		c.JSON(http.StatusOK, PoCAPIResponse{
			Code:    200,
			Message: "success",
			Data: gin.H{
				"fundCode": fundCode,
				"scaled":   "0",
				"unit":     z,
			},
		})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, PoCAPIResponse{Code: 500, Message: err.Error()})
		return
	}
	scaled, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		c.JSON(http.StatusInternalServerError, PoCAPIResponse{Code: 500, Message: "invalid inventory value"})
		return
	}
	u := scaledIntToDecimal(scaled)
	fu, _ := u.Float64()
	c.JSON(http.StatusOK, PoCAPIResponse{
		Code:    200,
		Message: "success",
		Data: gin.H{
			"fundCode": fundCode,
			"scaled":   strconv.FormatInt(scaled, 10),
			"unit":     fu,
		},
	})
}

type addInventoryBody struct {
	Unit decimal.Decimal `json:"unit" binding:"required"`
}

// AddInventory increments inventory for a fund (Redis INCRBY on scaled units). Intended for demo seeding.
func (h *FundHandlers) AddInventory(c *gin.Context) {
	fundCode := c.Param("fund_code")
	if fundCode == "" {
		c.JSON(http.StatusBadRequest, PoCAPIResponse{Code: 400, Message: "fund_code required"})
		return
	}
	var body addInventoryBody
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, PoCAPIResponse{Code: 400, Message: err.Error()})
		return
	}
	unit := body.Unit.Round(4)
	if unit.LessThanOrEqual(decimal.Zero) {
		c.JSON(http.StatusBadRequest, PoCAPIResponse{Code: 400, Message: "unit must be positive"})
		return
	}
	scaled, err := decimalToScaledInt(unit)
	if err != nil {
		c.JSON(http.StatusBadRequest, PoCAPIResponse{Code: 400, Message: err.Error()})
		return
	}
	ctx := c.Request.Context()
	key := redis.InvKey(fundCode)
	newScaled, err := h.Redis.RDB.IncrBy(ctx, key, scaled).Result()
	if err != nil {
		c.JSON(http.StatusInternalServerError, PoCAPIResponse{Code: 500, Message: err.Error()})
		return
	}
	u := scaledIntToDecimal(newScaled)
	fu, _ := u.Float64()
	addedFloat, _ := unit.Float64()
	c.JSON(http.StatusOK, PoCAPIResponse{
		Code:    200,
		Message: "success",
		Data: gin.H{
			"fundCode":    fundCode,
			"addedScaled": strconv.FormatInt(scaled, 10),
			"addedUnit":   addedFloat,
			"scaled":      strconv.FormatInt(newScaled, 10),
			"unit":        fu,
		},
	})
}

// KeyTTL describes Redis TTL for a single key (Redis TTL semantics).
type KeyTTL struct {
	Label       string `json:"label"`
	Key         string `json:"key"`
	Description string `json:"description,omitempty"`
	TTLSeconds  int64  `json:"ttlSeconds"` // -3 not queried (template), -2 missing, -1 no expiry, ≥0 seconds remaining
}

// ttlNotApplicable when identifiers were not supplied; no Redis TTL was run.
const ttlNotApplicable int64 = -3

func uniqueStrings(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

// KeyTTLs returns TTL (seconds remaining) for all PoC key families (demo UI shows templates when ids are omitted).
func (h *FundHandlers) KeyTTLs(c *gin.Context) {
	fundCode := c.Param("fund_code")
	if fundCode == "" {
		c.JSON(http.StatusBadRequest, PoCAPIResponse{Code: 400, Message: "fund_code required"})
		return
	}
	reservedID := strings.TrimSpace(c.Query("reservedId"))
	txnos := append([]string(nil), c.QueryArray("transactionNo")...)
	txnos = uniqueStrings(txnos)

	ctx := c.Request.Context()

	type plan struct {
		label       string
		key         string
		description string
		queryTTL    bool
	}

	plans := []plan{
		{
			label:       "inventory",
			key:         redis.InvKey(fundCode),
			description: "Scaled inventory (value * 10_000); typically persists without TTL",
			queryTTL:    true,
		},
	}
	for _, tn := range txnos {
		plans = append(plans, plan{
			label:       "idempotency lock",
			key:         redis.LockKey(tn),
			description: `String; value is reservedId; TTL = reserve window`,
			queryTTL:    true,
		})
	}
	if len(txnos) == 0 {
		plans = append(plans, plan{
			label:       "idempotency lock",
			key:         "fund:lock:<transactionNo>",
			description: "Set transactionNo fields to load real key + TTL",
			queryTTL:    false,
		})
	}
	if reservedID != "" {
		plans = append(plans,
			plan{
				label:       "reservation",
				key:         redis.ResvKey(reservedID),
				description: "Hash fields: fundCode, scaledUnits, transactionNo, transactionType",
				queryTTL:    true,
			},
			plan{
				label:       "rollback helper",
				key:         redis.RollbackKey(reservedID),
				description: "fundCode:scaledUnits; TTL reserve + rollback buffer",
				queryTTL:    true,
			},
		)
	} else {
		plans = append(plans,
			plan{
				label:       "reservation",
				key:         "fund:resv:<reservedId>",
				description: "Set reservedId after reserve to see live TTL",
				queryTTL:    false,
			},
			plan{
				label:       "rollback helper",
				key:         "fund:rb:<reservedId>",
				description: "Outlives resv TTL so expiry listener can restore inventory",
				queryTTL:    false,
			},
		)
	}

	out := make([]KeyTTL, 0, len(plans))
	for _, p := range plans {
		ttl := ttlNotApplicable
		if p.queryTTL {
			n, err := h.Redis.RDB.Do(ctx, "TTL", p.key).Int64()
			if err != nil {
				c.JSON(http.StatusInternalServerError, PoCAPIResponse{Code: 500, Message: err.Error()})
				return
			}
			ttl = n
		}
		out = append(out, KeyTTL{
			Label:       p.label,
			Key:         p.key,
			Description: p.description,
			TTLSeconds:  ttl,
		})
	}

	c.JSON(http.StatusOK, PoCAPIResponse{
		Code:    200,
		Message: "success",
		Data: gin.H{
			"fundCode": fundCode,
			"keys":     out,
		},
	})
}

// maxDecimal1814 is the upper bound for Decimal(18,4) (14 integer digits, 4 fractional).
var maxDecimal1814 = decimal.RequireFromString("99999999999999.9999")

func decimalToScaledInt(d decimal.Decimal) (int64, error) {
	if d.GreaterThan(maxDecimal1814) {
		return 0, fmt.Errorf("unit exceeds Decimal(18,4) range")
	}
	scaled := d.Mul(decimal.NewFromInt(redis.ScaleFactor))
	if !scaled.Equal(scaled.Round(0)) {
		return 0, fmt.Errorf("unit has more than 4 decimal places")
	}
	return scaled.IntPart(), nil
}

func scaledIntToDecimal(scaled int64) decimal.Decimal {
	return decimal.NewFromInt(scaled).Div(decimal.NewFromInt(redis.ScaleFactor))
}

func toInt64(v interface{}) (int64, error) {
	switch x := v.(type) {
	case int64:
		return x, nil
	case int:
		return int64(x), nil
	case string:
		return strconv.ParseInt(x, 10, 64)
	default:
		return strconv.ParseInt(fmt.Sprint(x), 10, 64)
	}
}

// Config exposes current TTL settings (env at startup, then in-memory updates from PATCH).
func (h *FundHandlers) Config(c *gin.Context) {
	res := h.Redis.ReserveTTL()
	buf := h.Redis.RollbackTTLBuffer()
	c.JSON(http.StatusOK, PoCAPIResponse{
		Code:    200,
		Message: "success",
		Data: gin.H{
			"reserveTTLSeconds":        res,
			"rollbackTTLBufferSeconds": buf,
			"rollbackKeyTTLSeconds":    res + buf,
		},
	})
}

type patchConfigBody struct {
	ReserveTTLSeconds *int `json:"reserveTTLSeconds"`
}

// PatchConfig updates runtime reserve TTL (applies to new reserves only).
func (h *FundHandlers) PatchConfig(c *gin.Context) {
	var body patchConfigBody
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, PoCAPIResponse{Code: 400, Message: err.Error()})
		return
	}
	if body.ReserveTTLSeconds == nil {
		c.JSON(http.StatusBadRequest, PoCAPIResponse{Code: 400, Message: "reserveTTLSeconds is required"})
		return
	}
	if err := h.Redis.SetReserveTTL(*body.ReserveTTLSeconds); err != nil {
		c.JSON(http.StatusBadRequest, PoCAPIResponse{Code: 400, Message: err.Error()})
		return
	}
	h.Config(c)
}

// Health for readiness checks.
func (h *FundHandlers) Health(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
	defer cancel()
	if err := h.Redis.RDB.Ping(ctx).Err(); err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"status": "down", "error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}
