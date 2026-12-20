package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/trading"
	"ti-relay-trader/internal/worker"
)

//go:embed huaxinweb/*
var hxWeb embed.FS

func runHuaxinTerminal(args []string, out io.Writer) error {
	usage := errors.New("usage: relayctl test-huaxin-terminal -config RECEIPTS -profile NAME -account ID -sender PRIVATE_TEST_ROUTES [-port 9176]")
	fs := flag.NewFlagSet("test-huaxin-terminal", flag.ContinueOnError)
	v := receiptFlags(fs, usage, "sender")
	port := fs.Int("port", 9176, "")
	if fs.Parse(args) != nil || fs.NArg() != 0 || len(v) != 4 || *port < 1024 || *port > 65535 ||
		!privateTrialPath(v["config"], false) || !privateTrialPath(v["sender"], false) || !privateTrialPath(filepath.Dir(v["sender"]), true) {
		return usage
	}
	cfg, err := receiptProfile(v)
	if err != nil {
		return errTrialSender
	}
	if _, err = trialSender(v["sender"], cfg); err != nil || cfg.Accounts[0].AccountID != v["account"] {
		return errTrialSender
	}
	pg, err := pgx.ParseConfig(cfg.Database.DSN)
	if err != nil || pg.Database != cfg.Database.ExpectedName || !strings.HasSuffix(pg.Database, "_test") {
		return errTrialSender
	}
	opts, err := redis.ParseURL(cfg.Redis.URL)
	if err != nil {
		return errTrialSender
	}
	opts.MaxRetries, opts.Protocol, opts.ContextTimeoutEnabled = -1, 2, true
	t := hxTerminal{account: v["account"], day: hxToday(), senderFile: v["sender"], receiver: cfg, db: stdlib.OpenDB(*pg), cache: redis.NewClient(opts),
		verify: worker.ProfileBindingCheckURL(cfg.Worker.HealthURL, "test", cfg.AccountProfile())}
	defer t.db.Close()
	defer t.cache.Close()
	host := "127.0.0.1:" + strconv.Itoa(*port)
	ln, err := net.Listen("tcp4", host)
	if err != nil {
		return errors.New("本机端口不可用")
	}
	defer ln.Close()
	logFile := filepath.Join(filepath.Dir(t.senderFile), "huaxin-terminal.log")
	if err = t.openLog(logFile); err != nil {
		return err
	}
	defer t.log.Close()
	if err = t.note("系统", "本机华鑫仿真现货终端启动 · "+t.day); err != nil {
		return err
	}
	var key [24]byte
	rand.Read(key[:])
	pass := hex.EncodeToString(key[:])
	server := http.Server{Handler: t.handler(host, pass), ReadHeaderTimeout: 4 * time.Second, ReadTimeout: 8 * time.Second, WriteTimeout: 90 * time.Second, IdleTimeout: 60 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	done := make(chan error, 1)
	go func() { done <- server.Serve(ln) }()
	fmt.Fprintf(out, "华鑫仿真 · %s · http://%s/ · 用户 relay · 本次口令 %s\n本机日志 %s\n", t.account, host, pass, logFile)
	select {
	case <-ctx.Done():
		if err := server.Shutdown(context.Background()); err != nil {
			return err
		}
		<-done
		return t.note("系统", "本机终端停止，未自动撤单")
	case <-done:
		return errors.New("本机终端停止服务")
	}
}

func (t *hxTerminal) handler(host, password string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'; object-src 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		ip, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil || !net.ParseIP(ip).IsLoopback() || r.Host != host || r.Header.Get("Forwarded") != "" || r.Header.Get("X-Forwarded-For") != "" {
			http.NotFound(w, r)
			return
		}
		user, pass, ok := r.BasicAuth()
		if !ok || user != "relay" || password == "" || subtle.ConstantTimeCompare([]byte(pass), []byte(password)) != 1 {
			w.Header().Set("WWW-Authenticate", `Basic realm="Relay Huaxin TEST"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /", "GET /terminal.css", "GET /terminal.js":
			file := map[string]string{"/": "index.html", "/terminal.css": "terminal.css", "/terminal.js": "terminal.js"}[r.URL.Path]
			raw, err := hxWeb.ReadFile("huaxinweb/" + file)
			if err != nil {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", map[string]string{".html": "text/html; charset=utf-8", ".css": "text/css", ".js": "text/javascript"}[filepath.Ext(file)])
			w.Write(raw)
		case "GET /state":
			ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
			defer cancel()
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(t.snapshot(ctx))
		case "POST /action":
			if r.Header.Get("Origin") != "http://"+host || r.Header.Get("Content-Type") != "application/json" || r.Header.Get("X-Huaxin-Test") != "manual" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			var a hxAction
			d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
			d.DisallowUnknownFields()
			if d.Decode(&a) != nil || d.Decode(new(any)) != io.EOF {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), 65*time.Second)
			defer cancel()
			result, err := t.act(ctx, a)
			w.Header().Set("Content-Type", "application/json")
			if err != nil {
				t.mu.Lock()
				t.note("错误", a.ID+" · "+err.Error())
				t.mu.Unlock()
				w.WriteHeader(http.StatusConflict)
				result.Message = err.Error()
			}
			json.NewEncoder(w).Encode(result)
		default:
			http.NotFound(w, r)
		}
	})
}

type hxView struct {
	Account   string                          `json:"account"`
	Day       string                          `json:"day"`
	Gateway   redisstream.HuaxinTerminalState `json:"gateway"`
	Problem   string                          `json:"problem"`
	Limits    hxLimits                        `json:"limits"`
	Paused    bool                            `json:"paused"`
	Counts    *hxCounts                       `json:"counts"`
	Targets   []hxTarget                      `json:"targets"`
	Key       string                          `json:"key"`
	Orders    []trading.Order                 `json:"orders"`
	Cancels   []ledger.OrderCancelAttempt     `json:"cancels"`
	Positions []trading.Position              `json:"positions"`
	Asset     *trading.Asset                  `json:"asset"`
	Logs      []hxRecord                      `json:"logs"`
}

func (t *hxTerminal) snapshot(ctx context.Context) hxView {
	t.mu.Lock()
	defer t.mu.Unlock()
	v := hxView{Account: t.account, Day: t.day, Limits: t.limits, Paused: t.paused}
	if t.day != hxToday() {
		v.Problem = "测评日期已变，请重新启动本机终端"
		return v
	}
	conn := t.cache.Conn()
	defer conn.Close()
	h, err := t.gateway(ctx, conn)
	v.Gateway = h
	if err != nil {
		v.Problem = err.Error()
	}
	connection := "柜台未就绪"
	if h.Broker {
		connection = "交易连接成功"
	}
	t.change("connection", "系统", fmt.Sprintf("%s · 会话 %s · 报单 %t · 撤单 %t · %s", connection, h.Session, h.Submit, h.Cancel, v.Problem))
	c, err := hxFlow(ctx, t.db, t.account, t.day)
	if err != nil {
		v.Problem = err.Error()
	} else {
		v.Counts = &c
	}
	repo := ledger.NewRepository(t.db)
	orders, e1 := repo.ListOrders(ctx, trading.OrderQuery{AccountID: t.account, TradeDate: t.day, Limit: 500})
	cancels, e2 := repo.ListOrderCancelAttempts(ctx, ledger.OrderCancelAttemptQuery{AccountID: t.account, TradeDate: t.day, Limit: 500})
	targets, e3 := t.targets(ctx, h.Session, "", "")
	if e1 != nil || e2 != nil || e3 != nil {
		v.Problem = "当日委托或撤单记录不可用"
	} else {
		for i := range orders {
			o := &orders[i]
			o.AdapterContext = nil
			category := "交易"
			if o.RejectCode != "" || o.RejectMessage != "" {
				category = "错误"
			}
			t.change("order:"+o.GatewayOrderID, category, hxOrderSummary(*o))
		}
		for i := range cancels {
			a := &cancels[i]
			a.RawPayload = nil
			a.AdapterContext = nil
			category := "交易"
			if a.Code != "" || a.Status == "rejected" {
				category = "错误"
			}
			t.change("cancel:"+a.AttemptID, category, fmt.Sprintf("撤单 %s · %s · %s %s %s", a.GatewayOrderID, a.AttemptID, a.Status, a.Code, a.Message))
		}
		v.Orders, v.Cancels, v.Targets, v.Key = orders, cancels, targets, hxTargetKey(targets)
	}
	if asset, err := repo.GetLatestAsset(ctx, t.account); err == nil {
		v.Asset = &asset
	}
	if positions, err := repo.ListPositions(ctx, trading.PositionQuery{AccountID: t.account, Limit: 500}); err == nil {
		for i := range positions {
			positions[i].ShareholderID = ""
		}
		v.Positions = positions
	} else {
		t.change("positions", "错误", "持仓账本不可用，不能据此判定空仓")
	}
	if t.logErr != nil {
		v.Problem = t.logErr.Error()
	}
	v.Logs = append([]hxRecord(nil), t.records...)
	return v
}
