// Package simulator emulates a cabinet monitoring device so deployments can be
// verified without real hardware.
package simulator

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/rand"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultBaseURL is the gateway's default HTTP address.
	DefaultBaseURL = "http://127.0.0.1:8600"
	// DefaultOneKey is the device identifier used by the documented examples.
	DefaultOneKey = "26100206"
	// DefaultCabinets is the default number of simulated cabinets.
	DefaultCabinets = 5
	// DefaultInterval is the default delay between rounds.
	DefaultInterval = 3 * time.Second

	profileEvery = 10
	countsEvery  = 20
)

// Config controls the simulated device.
type Config struct {
	BaseURL  string
	OneKey   string
	Cabinets int
	Interval time.Duration
	AlarmNum int
	BaseTemp float64
	BaseHum  float64
	Jitter   float64
	OutTemp  float64
	Client   *http.Client
	Logger   *slog.Logger
}

type runner struct {
	cfg    Config
	client *http.Client
	log    *slog.Logger
	rng    *rand.Rand
}

type countsPayload struct {
	OneKey     string `json:"onekey"`
	AirCount   int    `json:"aircount"`
	MPDCount   int    `json:"mpdcount"`
	CabCount   int    `json:"cabcount"`
	UPSCount   int    `json:"upscount"`
	FireCount  int    `json:"firecount"`
	SmokeCount int    `json:"smokecount"`
	WaterCount int    `json:"watercount"`
	ElecCount  int    `json:"eleccount"`
	THCCount   int    `json:"thccount"`
}

type profileEnvelope struct {
	Profile profilePayload `json:"profile"`
}

type profilePayload struct {
	OneKey  string  `json:"onekey"`
	IP      string  `json:"ip"`
	Version string  `json:"version"`
	Temp    float64 `json:"temp"`
	Hum     float64 `json:"hum"`
	OTemp   float64 `json:"otemp"`
}

type cabEnvelope struct {
	Cab []cabPayload `json:"cab"`
}

type cabPayload struct {
	OneKey string `json:"onekey"`
	Num    int    `json:"num"`
	Temp1  string `json:"temp1"`
	Temp2  string `json:"temp2"`
	Hum    string `json:"hum"`
	Door   string `json:"door"`
	Locks  string `json:"locks"`
}

type fsweEnvelope struct {
	Fswe []fswePayload `json:"fswe"`
}

type fswePayload struct {
	OneKey string  `json:"onekey"`
	Type   int     `json:"type"`
	Num    int     `json:"num"`
	State  int     `json:"state"`
	Value  float64 `json:"value"`
	Rele   int     `json:"rele"`
	Remark string  `json:"remark"`
}

// RunOnce sends one complete sample (inventory, profile, every cabinet and
// smoke sensor) and returns the first error encountered.
func RunOnce(ctx context.Context, cfg Config) error {
	r, err := newRunner(cfg)
	if err != nil {
		return err
	}
	if err := r.sendCounts(ctx); err != nil {
		return err
	}
	if err := r.sendProfile(ctx); err != nil {
		return err
	}
	if err := r.sendRound(ctx); err != nil {
		return err
	}
	r.log.Info("simulated one round",
		"target", r.cfg.BaseURL, "onekey", r.cfg.OneKey, "cabinets", r.cfg.Cabinets)
	return nil
}

// Run emulates a device forever, sending a round every Interval until ctx is
// cancelled. Transport errors are logged and retried on the next round.
func Run(ctx context.Context, cfg Config) error {
	r, err := newRunner(cfg)
	if err != nil {
		return err
	}
	r.log.Info("simulator started",
		"target", r.cfg.BaseURL,
		"onekey", r.cfg.OneKey,
		"cabinets", r.cfg.Cabinets,
		"interval", r.cfg.Interval,
		"alarm_num", r.cfg.AlarmNum)

	if err := r.sendCounts(ctx); err != nil && ctx.Err() == nil {
		r.log.Warn("initial inventory failed", "error", err)
	}
	if err := r.sendProfile(ctx); err != nil && ctx.Err() == nil {
		r.log.Warn("initial profile failed", "error", err)
	}

	ticker := time.NewTicker(r.cfg.Interval)
	defer ticker.Stop()
	for round := 0; ; round++ {
		if round > 0 {
			select {
			case <-ctx.Done():
				return nil
			case <-ticker.C:
			}
		}
		if err := r.sendRound(ctx); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			r.log.Warn("simulated round failed", "round", round, "error", err)
		} else {
			r.log.Info("simulated round", "round", round, "cabinets", r.cfg.Cabinets)
		}
		if round > 0 && round%profileEvery == 0 {
			if err := r.sendProfile(ctx); err != nil && ctx.Err() == nil {
				r.log.Warn("profile refresh failed", "error", err)
			}
		}
		if round > 0 && round%countsEvery == 0 {
			if err := r.sendCounts(ctx); err != nil && ctx.Err() == nil {
				r.log.Warn("inventory refresh failed", "error", err)
			}
		}
	}
}

func newRunner(cfg Config) (*runner, error) {
	if err := normalize(&cfg); err != nil {
		return nil, err
	}
	client := cfg.Client
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second}
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &runner{
		cfg:    cfg,
		client: client,
		log:    logger,
		rng:    rand.New(rand.NewSource(time.Now().UnixNano())),
	}, nil
}

func normalize(cfg *Config) error {
	cfg.BaseURL = strings.TrimSpace(cfg.BaseURL)
	if cfg.BaseURL == "" {
		cfg.BaseURL = DefaultBaseURL
	}
	if !strings.Contains(cfg.BaseURL, "://") {
		cfg.BaseURL = "http://" + cfg.BaseURL
	}
	parsed, err := url.Parse(cfg.BaseURL)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return fmt.Errorf("invalid target URL %q", cfg.BaseURL)
	}
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")

	cfg.OneKey = strings.TrimSpace(cfg.OneKey)
	if cfg.OneKey == "" {
		cfg.OneKey = DefaultOneKey
	}
	if len(cfg.OneKey) > 64 {
		return fmt.Errorf("onekey is longer than 64 characters")
	}
	if cfg.Cabinets == 0 {
		cfg.Cabinets = DefaultCabinets
	}
	if cfg.Cabinets < 1 || cfg.Cabinets > 99 {
		return fmt.Errorf("cabinets must be between 1 and 99")
	}
	if cfg.Interval == 0 {
		cfg.Interval = DefaultInterval
	}
	if cfg.Interval < 200*time.Millisecond {
		return fmt.Errorf("interval must be at least 200ms")
	}
	if cfg.AlarmNum < 0 || cfg.AlarmNum > 99 {
		return fmt.Errorf("alarm num must be between 0 and 99")
	}
	if cfg.Jitter < 0 {
		return fmt.Errorf("jitter must not be negative")
	}
	return nil
}

func (r *runner) sendCounts(ctx context.Context) error {
	return r.post(ctx, "/registChest", countsPayload{
		OneKey:     r.cfg.OneKey,
		CabCount:   r.cfg.Cabinets,
		SmokeCount: r.cfg.Cabinets,
		THCCount:   r.cfg.Cabinets,
	})
}

func (r *runner) sendProfile(ctx context.Context) error {
	return r.post(ctx, "/uploadInfo", profileEnvelope{Profile: profilePayload{
		OneKey:  r.cfg.OneKey,
		IP:      "127.0.0.1",
		Version: "sim-1.0",
		Temp:    round1(r.cfg.BaseTemp + 1),
		Hum:     clamp(round1(r.cfg.BaseHum+10), 0, 100),
		OTemp:   r.cfg.OutTemp,
	}})
}

func (r *runner) sendRound(ctx context.Context) error {
	for num := 1; num <= r.cfg.Cabinets; num++ {
		if err := r.sendCab(ctx, num); err != nil {
			return err
		}
		if err := r.sendSmoke(ctx, num); err != nil {
			return err
		}
	}
	return nil
}

func (r *runner) sendCab(ctx context.Context, num int) error {
	temp1 := round1(r.cfg.BaseTemp + r.jitter())
	temp2 := round1(r.cfg.BaseTemp + 0.2 + r.jitter())
	hum := clamp(round1(r.cfg.BaseHum+r.rng.Float64()*10), 0, 100)
	return r.post(ctx, "/uploadInfo", cabEnvelope{Cab: []cabPayload{{
		OneKey: r.cfg.OneKey,
		Num:    num,
		Temp1:  strconv.FormatFloat(temp1, 'f', 1, 64),
		Temp2:  strconv.FormatFloat(temp2, 'f', 1, 64),
		Hum:    strconv.FormatFloat(hum, 'f', 1, 64),
		Door:   r.randomPair(),
		Locks:  r.randomPair(),
	}}})
}

func (r *runner) sendSmoke(ctx context.Context, num int) error {
	state := 0
	if num == r.cfg.AlarmNum {
		state = 1
	}
	return r.post(ctx, "/uploadInfo", fsweEnvelope{Fswe: []fswePayload{{
		OneKey: r.cfg.OneKey,
		Type:   2,
		Num:    num,
		State:  state,
		Value:  -1,
		Rele:   -1,
		Remark: "-",
	}}})
}

func (r *runner) post(ctx context.Context, path string, payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal %s payload: %w", path, err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, r.cfg.BaseURL+path, bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("build %s request: %w", path, err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := r.client.Do(request)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(response.Body, 64<<10))
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("%s: unexpected status %s", path, response.Status)
	}
	var reply struct {
		Success *bool  `json:"success"`
		Msg     string `json:"msg"`
	}
	if json.Unmarshal(body, &reply) == nil && reply.Success != nil && !*reply.Success {
		return fmt.Errorf("%s: %s", path, reply.Msg)
	}
	return nil
}

func (r *runner) jitter() float64 {
	if r.cfg.Jitter == 0 {
		return 0
	}
	return (r.rng.Float64()*2 - 1) * r.cfg.Jitter
}

func (r *runner) randomPair() string {
	first := r.rng.Intn(2)
	second := r.rng.Intn(2)
	return strconv.Itoa(first) + strconv.Itoa(second)
}

func round1(value float64) float64 {
	return math.Round(value*10) / 10
}

func clamp(value, low, high float64) float64 {
	if value < low {
		return low
	}
	if value > high {
		return high
	}
	return value
}
