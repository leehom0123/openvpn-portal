package status

import (
	"encoding/csv"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Client 一条在线 CLIENT_LIST 记录（按列名定位，容忍 2.5/2.6 列序差异）。
type Client struct {
	CommonName string
	RealAddr   string
	BytesRx    int64
	BytesTx    int64
	Since      time.Time
}

// Route 一条 ROUTING_TABLE 记录。
type Route struct {
	VirtualIP  string
	CommonName string
	LastRef    time.Time
}

// Snapshot 状态文件的一次解析结果。
type Snapshot struct {
	Updated time.Time
	Stale   bool
	Clients map[string]*Client // key: common name
	Routes  map[string]*Route  // key: virtual ip
}

func (s *Snapshot) RouteForIP(ip string) *Route {
	if s == nil {
		return nil
	}
	return s.Routes[ip]
}

func (s *Snapshot) ClientForCN(cn string) *Client {
	if s == nil {
		return nil
	}
	return s.Clients[cn]
}

// Reader 周期性读取并缓存 OpenVPN status 文件（version 2）。
type Reader struct {
	path string
	life time.Duration
	mu   sync.RWMutex
	snap *Snapshot
	lerr error
}

func NewReader(path string, staleAfter time.Duration) *Reader {
	return &Reader{path: path, life: staleAfter}
}

func (r *Reader) Refresh() {
	snap, err := ParseFile(r.path)
	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil {
		r.lerr = err
		if r.snap != nil {
			r.snap.Stale = true
		}
		return
	}
	r.lerr = nil
	r.snap = snap
}

func (r *Reader) Snapshot() *Snapshot {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.snap == nil {
		return &Snapshot{Clients: map[string]*Client{}, Routes: map[string]*Route{}, Stale: true}
	}
	s := *r.snap
	s.Stale = r.snap.Stale || time.Since(r.snap.Updated) > r.life
	return &s
}

func (r *Reader) Err() error {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.lerr
}

// ParseFile 读取并解析 v2 状态文件。
func ParseFile(path string) (*Snapshot, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(strings.NewReader(string(b)))
}

// Parse 解析 status-version 2 格式。
func Parse(r io.Reader) (*Snapshot, error) {
	cr := csv.NewReader(r)
	cr.FieldsPerRecord = -1
	snap := &Snapshot{Clients: map[string]*Client{}, Routes: map[string]*Route{}}
	var clientCols, routeCols []string
	mode := ""
	for {
		row, err := cr.Read()
		if err != nil {
			if err == io.EOF {
				return nil, io.ErrUnexpectedEOF
			}
			return nil, err
		}
		if len(row) == 0 || row[0] == "" {
			continue
		}
		switch {
		case row[0] == "END":
			if snap.Updated.IsZero() || len(clientCols) == 0 || len(routeCols) == 0 {
				return nil, fmt.Errorf("状态文件缺少有效时间或表头")
			}
			return snap, nil
		case row[0] == "TIME" && len(row) >= 2:
			snap.Updated = parseOpenVPNTimestamp(row[1])
			if len(row) >= 3 {
				if epoch := parseOpenVPNTimestamp(row[2]); !epoch.IsZero() {
					snap.Updated = epoch
				}
			}
		case row[0] == "HEADER" && len(row) >= 2 && row[1] == "CLIENT_LIST" && strings.Contains(strings.Join(row, ","), "Common Name"):
			clientCols = row[2:]
			mode = "client"
		case row[0] == "HEADER" && len(row) >= 2 && row[1] == "ROUTING_TABLE" && strings.Contains(strings.Join(row, ","), "Virtual Address"):
			routeCols = row[2:]
			mode = "route"
		case row[0] == "CLIENT_LIST" && mode == "client":
			c := &Client{}
			idx := colIndex(clientCols)
			setCol(idx, row, "Common Name", &c.CommonName)
			setCol(idx, row, "Real Address", &c.RealAddr)
			c.BytesRx = atoi64(col(idx, row, "Bytes Received"))
			c.BytesTx = atoi64(col(idx, row, "Bytes Sent"))
			c.Since = parseOpenVPNTimestamp(firstNonEmpty(
				col(idx, row, "Connected Since (time_t)"), col(idx, row, "Connected Since")))
			if c.CommonName != "" {
				snap.Clients[c.CommonName] = c
			}
		case row[0] == "ROUTING_TABLE" && mode == "route":
			rt := &Route{}
			idx := colIndex(routeCols)
			setCol(idx, row, "Virtual Address", &rt.VirtualIP)
			setCol(idx, row, "Common Name", &rt.CommonName)
			rt.LastRef = parseOpenVPNTimestamp(firstNonEmpty(
				col(idx, row, "Last Ref (time_t)"), col(idx, row, "Last Ref")))
			if ip := strings.TrimSpace(rt.VirtualIP); ip != "" {
				snap.Routes[ip] = rt
			}
		}
	}
}

func colIndex(cols []string) map[string]int {
	m := make(map[string]int, len(cols))
	for i, c := range cols {
		m[c] = i + 1 // 数据行第 0 列是 CLIENT_LIST/ROUTING_TABLE 标记
	}
	return m
}

func col(idx map[string]int, row []string, name string) string {
	if i, ok := idx[name]; ok && i < len(row) {
		return row[i]
	}
	return ""
}

func setCol(idx map[string]int, row []string, name string, dst *string) {
	if v := col(idx, row, name); v != "" {
		*dst = v
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func atoi64(s string) int64 {
	var n int64
	s = strings.TrimSpace(s)
	neg := false
	if strings.HasPrefix(s, "-") {
		neg, s = true, s[1:]
	}
	for _, ch := range s {
		if ch < '0' || ch > '9' {
			break
		}
		n = n*10 + int64(ch-'0')
	}
	if neg {
		return -n
	}
	return n
}

// OpenVPN 时间格式：Mon Jan 2 15:04:05 2006（本地时区）与 epoch 两种。
func parseOpenVPNTimestamp(s string) time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}
	}
	if allDigits(s) {
		if n, err := strconv.ParseInt(s, 10, 64); err == nil && n > 1e8 {
			return time.Unix(n, 0)
		}
	}
	for _, layout := range []string{"Mon Jan 2 15:04:05 2006", "Mon Jan _2 15:04:05 2006"} {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return t
		}
	}
	return time.Time{}
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, ch := range s {
		if ch < '0' || ch > '9' {
			return false
		}
	}
	return true
}
