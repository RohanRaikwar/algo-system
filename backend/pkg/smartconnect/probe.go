package smartconnect

import (
	"context"
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptrace"
	"sort"
	"time"
)

// ProbeStep is the timing of one HTTPS request, in milliseconds.
type ProbeStep struct {
	DNSMS     float64 `json:"dns_ms"`
	ConnectMS float64 `json:"connect_ms"`
	TLSMS     float64 `json:"tls_ms"`
	TTFBMS    float64 `json:"ttfb_ms"` // request sent until the first response byte
	TotalMS   float64 `json:"total_ms"`
	Reused    bool    `json:"reused"` // the connection came from the pool
	Status    int     `json:"status,omitempty"`
	Error     string  `json:"error,omitempty"`
}

// ProbeResult is a LatencyProbe: one request on a new connection and n on
// the live pooled one. Nothing in it carries a token or a header.
type ProbeResult struct {
	At       time.Time   `json:"at"`
	Route    string      `json:"route"`
	Cold     ProbeStep   `json:"cold"`
	Reused   []ProbeStep `json:"reused"`
	MinMS    float64     `json:"reused_min_ms"`
	AvgMS    float64     `json:"reused_avg_ms"`
	P95MS    float64     `json:"reused_p95_ms"`
	MaxMS    float64     `json:"reused_max_ms"`
	Errors   int         `json:"errors"`
	Requests int         `json:"requests"`
}

// LatencyProbe times Angel's API without touching an order: the same real
// route and headers WarmOnce uses (so it is the path an order takes). One
// request goes over a new connection on a throwaway transport (DNS, TCP,
// TLS, first byte), then n over the live client's pooled connection.
func (sc *SmartConnect) LatencyProbe(ctx context.Context, n int) ProbeResult {
	if n < 1 {
		n = 5
	}
	res := ProbeResult{At: time.Now(), Route: warmRoute}
	cold := sc.httpClient
	if tr, ok := sc.httpClient.Transport.(*http.Transport); ok {
		c := tr.Clone()
		c.DisableKeepAlives = true
		cold = &http.Client{Transport: c, Timeout: sc.httpClient.Timeout}
		defer c.CloseIdleConnections()
	} else if sc.httpClient.Transport == nil {
		c := http.DefaultTransport.(*http.Transport).Clone()
		c.DisableKeepAlives = true
		c.TLSClientConfig = &tls.Config{}
		cold = &http.Client{Transport: c, Timeout: sc.httpClient.Timeout}
		defer c.CloseIdleConnections()
	}
	res.Cold = sc.probeOnce(ctx, cold)
	var totals []float64
	for i := 0; i < n; i++ {
		if ctx.Err() != nil {
			break
		}
		s := sc.probeOnce(ctx, sc.httpClient)
		res.Reused = append(res.Reused, s)
		if s.Error == "" {
			totals = append(totals, s.TotalMS)
		}
	}
	res.Requests = 1 + len(res.Reused)
	if res.Cold.Error != "" {
		res.Errors++
	}
	res.Errors += len(res.Reused) - len(totals)
	if len(totals) > 0 {
		sort.Float64s(totals)
		sum := 0.0
		for _, v := range totals {
			sum += v
		}
		res.MinMS, res.MaxMS, res.AvgMS = totals[0], totals[len(totals)-1], sum/float64(len(totals))
		idx := (len(totals)*95 + 99) / 100 // nearest rank
		res.P95MS = totals[idx-1]
	}
	return res
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

// probeOnce sends one GET to the warm route on client and times its parts.
func (sc *SmartConnect) probeOnce(ctx context.Context, client *http.Client) ProbeStep {
	var s ProbeStep
	u, err := sc.buildURL(warmRoute)
	if err != nil {
		s.Error = "bad url"
		return s
	}
	var dnsAt, connAt, tlsAt, sentAt time.Time
	start := time.Now()
	trace := &httptrace.ClientTrace{
		DNSStart:          func(httptrace.DNSStartInfo) { dnsAt = time.Now() },
		DNSDone:           func(httptrace.DNSDoneInfo) { s.DNSMS = ms(time.Since(dnsAt)) },
		ConnectStart:      func(_, _ string) { connAt = time.Now() },
		ConnectDone:       func(_, _ string, _ error) { s.ConnectMS = ms(time.Since(connAt)) },
		TLSHandshakeStart: func() { tlsAt = time.Now() },
		TLSHandshakeDone:  func(tls.ConnectionState, error) { s.TLSMS = ms(time.Since(tlsAt)) },
		GotConn:           func(i httptrace.GotConnInfo) { s.Reused = i.Reused },
		WroteRequest:      func(httptrace.WroteRequestInfo) { sentAt = time.Now() },
		GotFirstResponseByte: func() {
			if !sentAt.IsZero() {
				s.TTFBMS = ms(time.Since(sentAt))
			}
		},
	}
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), http.MethodGet, u, nil)
	if err != nil {
		s.Error = "bad request"
		return s
	}
	req.Header = sc.requestHeaders()
	resp, err := client.Do(req)
	if err != nil {
		s.Error = "request failed"
		s.TotalMS = ms(time.Since(start))
		return s
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	s.TotalMS = ms(time.Since(start))
	s.Status = resp.StatusCode
	return s
}
