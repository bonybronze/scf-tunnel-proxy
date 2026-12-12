package main

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// resolveInputs accepts a single CSV, the merged CSV, or a CIDR run directory
// containing fofa_merged.csv or parts/*.csv.
func resolveInputs(path string) ([]string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("read input: %w", err)
	}
	if !info.IsDir() {
		return []string{path}, nil
	}

	merged := filepath.Join(path, "fofa_merged.csv")
	if fileExists(merged) {
		return []string{merged}, nil
	}
	parts, err := filepath.Glob(filepath.Join(path, "parts", "*.csv"))
	if err != nil {
		return nil, err
	}
	sort.Strings(parts)
	if len(parts) == 0 {
		return nil, fmt.Errorf("%s contains neither fofa_merged.csv nor parts/*.csv", path)
	}
	return parts, nil
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// readBaseQuery reads the base_query recorded by fofa-cidr-collector so the
// feed carries provenance without asking the operator to retype it.
func readBaseQuery(path string) string {
	dir := path
	if info, err := os.Stat(path); err == nil && !info.IsDir() {
		dir = filepath.Dir(path)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		return ""
	}
	var state struct {
		BaseQuery string `json:"base_query"`
	}
	if json.Unmarshal(raw, &state) != nil {
		return ""
	}
	return strings.TrimSpace(state.BaseQuery)
}

// forEachCandidate streams CSV rows through fn. It supports the field set
// written by fofa-cidr-collector: link,host,ip,port,protocol,title,country,
// region,city,domain (an added lastupdatetime column is also accepted).
func forEachCandidate(files []string, fn func(candidate) error) error {
	for _, path := range files {
		if err := readCSVFile(path, fn); err != nil {
			return err
		}
	}
	return nil
}

func readCSVFile(path string, fn func(candidate) error) error {
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	defer file.Close()

	reader := csv.NewReader(file)
	reader.FieldsPerRecord = -1
	reader.LazyQuotes = true
	reader.TrimLeadingSpace = true

	header, err := reader.Read()
	if err == io.EOF {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%s: read header: %w", path, err)
	}
	index := make(map[string]int, len(header))
	for i, name := range header {
		name = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(name, "\ufeff")))
		index[name] = i
	}
	if _, ok := index["port"]; !ok {
		return fmt.Errorf("%s: missing port column", path)
	}
	if _, ok := index["ip"]; !ok {
		if _, ok := index["host"]; !ok {
			return fmt.Errorf("%s: missing ip/host column", path)
		}
	}

	for {
		record, err := reader.Read()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%s: read row: %w", path, err)
		}
		cand, ok := parseCandidate(index, record)
		if !ok {
			continue
		}
		if err := fn(cand); err != nil {
			return err
		}
	}
}

func parseCandidate(index map[string]int, record []string) (candidate, bool) {
	get := func(name string) string {
		i, ok := index[name]
		if !ok || i < 0 || i >= len(record) {
			return ""
		}
		return strings.TrimSpace(record[i])
	}

	protocol := strings.ToLower(get("protocol"))
	if protocol != "" && protocol != "socks5" && protocol != "socks" {
		return candidate{}, false
	}

	ipText := get("ip")
	portText := get("port")
	if ipText == "" {
		host, port, err := net.SplitHostPort(get("host"))
		if err != nil {
			return candidate{}, false
		}
		ipText, portText = host, port
	}
	addr, err := netip.ParseAddr(ipText)
	if err != nil {
		return candidate{}, false
	}
	addr = addr.Unmap()
	if !publicAddress(addr) {
		return candidate{}, false
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 || port == 25 {
		return candidate{}, false
	}

	out := candidate{IP: addr.String(), Port: port, Country: get("country")}
	if value := get("lastupdatetime"); value != "" {
		for _, layout := range []string{"2006-01-02 15:04:05", time.RFC3339} {
			if parsed, err := time.Parse(layout, value); err == nil {
				out.LastUpdate = parsed
				break
			}
		}
	}
	return out, true
}

// publicAddress rejects loopback, private, link-local, multicast, CGNAT and
// documentation ranges. The probe should never touch the operator's own LAN.
func publicAddress(addr netip.Addr) bool {
	if !addr.IsValid() || addr.IsUnspecified() || addr.IsLoopback() || addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsMulticast() ||
		addr.IsInterfaceLocalMulticast() {
		return false
	}
	if !addr.Is4() {
		return true
	}
	b := addr.As4()
	if b[0] == 0 {
		return false
	}
	// 100.64.0.0/10 carrier-grade NAT.
	if b[0] == 100 && b[1] >= 64 && b[1] <= 127 {
		return false
	}
	// 192.0.0.0/24, 192.0.2.0/24, 198.18.0.0/15, 198.51.100.0/24, 203.0.113.0/24.
	if b[0] == 192 && b[1] == 0 && (b[2] == 0 || b[2] == 2) {
		return false
	}
	if b[0] == 198 && (b[1] == 18 || b[1] == 19) {
		return false
	}
	if b[0] == 198 && b[1] == 51 && b[2] == 100 {
		return false
	}
	if b[0] == 203 && b[1] == 0 && b[2] == 113 {
		return false
	}
	return true
}
