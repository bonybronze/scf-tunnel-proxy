package main

import (
	"net"
	"strconv"
	"time"
)

const (
	statusVerified   = "verified"
	statusNoAuth     = "no_auth"
	statusAuthFail   = "auth_fail"
	statusCanaryFail = "canary_fail"
	statusAuthAny    = "auth_any"
	statusError      = "error"
)

// Credential is one ordered (username, password) spray attempt. The tool never
// builds a Cartesian product: the file order is the spray order.
type Credential struct {
	User string
	Pass string
}

type candidate struct {
	IP         string
	Port       int
	Country    string
	LastUpdate time.Time
}

func (c candidate) address() string {
	return net.JoinHostPort(c.IP, strconv.Itoa(c.Port))
}

func candidateKey(ip string, port int) string {
	return net.JoinHostPort(ip, strconv.Itoa(port))
}

// result is appended to results.ndjson for every attempted node. It is the
// resume source of truth and intentionally includes the winning credential.
type result struct {
	IP        string    `json:"ip"`
	Port      int       `json:"port"`
	Country   string    `json:"country,omitempty"`
	Status    string    `json:"status"`
	User      string    `json:"username,omitempty"`
	Pass      string    `json:"password,omitempty"`
	LatencyMS int64     `json:"latency_ms,omitempty"`
	Canary    string    `json:"canary,omitempty"`
	Error     string    `json:"error,omitempty"`
	CheckedAt time.Time `json:"checked_at"`
}

func (r result) key() string {
	return candidateKey(r.IP, r.Port)
}

type feedNode struct {
	Host       string    `json:"host"`
	Port       int       `json:"port"`
	AuthMode   string    `json:"auth_mode"`
	Username   string    `json:"username,omitempty"`
	Password   string    `json:"password,omitempty"`
	Country    string    `json:"country,omitempty"`
	LatencyMS  int64     `json:"latency_ms"`
	VerifiedAt time.Time `json:"verified_at"`
	Canary     string    `json:"canary,omitempty"`
}

type feedStats struct {
	Candidates int `json:"candidates"`
	Skipped    int `json:"skipped"`
	NoAuth     int `json:"no_auth"`
	AuthFail   int `json:"auth_fail"`
	CanaryFail int `json:"canary_fail"`
	AuthAny    int `json:"auth_any"`
	Errors     int `json:"errors"`
	Verified   int `json:"verified"`
}

type feedDocument struct {
	Version     int        `json:"version"`
	GeneratedAt time.Time  `json:"generated_at"`
	Query       string     `json:"query,omitempty"`
	Stats       feedStats  `json:"stats"`
	Nodes       []feedNode `json:"nodes"`
}
