//go:build entware_kn

package interfaces

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"magitrickle/constant"
	"magitrickle/models"
)

const (
	keeneticRCIBaseURL         = "http://127.0.0.1:79"
	keeneticRCIDialTimeout     = 500 * time.Millisecond
	keeneticRCITimeout         = 2 * time.Second
	keeneticRCITokenHeader     = "X-NDMA-TKN"
	keeneticRCITokenFileName   = "keenetic-rci.token"
	keeneticRCITokenMaxBytes   = 4096
	keeneticPolicyBodyLimit    = 16 << 20 // 16 MiB (streamed; route4/route6 are skipped without buffering)
	keeneticPolicyListLimit    = 256
	keeneticPolicyMarkMask     = 0x0fffffff
	keeneticPolicyMaxNameSize  = 256
	keeneticInterfaceBodyLimit = 2 << 20 // 2 MiB
	keeneticClientBodyLimit    = 2 << 20 // 2 MiB
	keeneticClientListLimit    = 4096
	keeneticClientMaxNameSize  = 128
)

var ErrInvalidKeeneticRCIToken = errors.New("invalid keenetic RCI token")

type KeeneticRouterSpecificAPI struct {
	BaseURL   string
	Client    *http.Client
	TokenPath string
}

type keeneticInterfaceMeta struct {
	Description   string `json:"description"`
	InterfaceName string `json:"interface-name"`
}

type keeneticInterfaceSystemNameRequest struct {
	Show struct {
		Interface struct {
			Name       string `json:"name"`
			SystemName string `json:"system-name"`
		} `json:"interface"`
	} `json:"show"`
}

type keeneticInterfaceSystemNameResponse struct {
	Show struct {
		Interface struct {
			SystemName string `json:"system-name"`
		} `json:"interface"`
	} `json:"show"`
}

func newKeeneticHTTPClient() *http.Client {
	return &http.Client{
		Timeout: keeneticRCITimeout,
		Transport: &http.Transport{
			DialContext: (&net.Dialer{Timeout: keeneticRCIDialTimeout}).DialContext,
			Proxy:       nil, // never route local RCI through HTTP_PROXY
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func NewKeeneticRouterSpecificAPI() *KeeneticRouterSpecificAPI {
	return &KeeneticRouterSpecificAPI{
		BaseURL: keeneticRCIBaseURL,
		Client:  newKeeneticHTTPClient(),
	}
}

func (a *KeeneticRouterSpecificAPI) GetIfaceAliases() (map[string]string, error) {
	interfaces, err := a.interfaceList()
	if err != nil {
		return nil, err
	}

	interfaceIDs := make([]string, 0, len(interfaces))
	for interfaceID, meta := range interfaces {
		if strings.TrimSpace(meta.Description) == "" && strings.TrimSpace(meta.InterfaceName) == "" {
			continue
		}
		interfaceIDs = append(interfaceIDs, interfaceID)
	}
	sort.Strings(interfaceIDs) // map order would make the choice between duplicate system names random

	systemNames, err := a.interfaceSystemNames(interfaceIDs)
	if err != nil {
		return nil, err
	}

	aliases := make(map[string]string, len(systemNames))
	fromDescription := make(map[string]bool, len(systemNames))
	for _, interfaceID := range interfaceIDs {
		systemName := systemNames[interfaceID]
		if systemName == "" {
			continue
		}

		meta := interfaces[interfaceID]
		alias := strings.TrimSpace(meta.Description)
		described := alias != ""
		if !described {
			alias = strings.TrimSpace(meta.InterfaceName)
		}
		if alias == "" || alias == systemName {
			continue
		}

		// Several Keenetic interfaces can share one system name (a Port "0" is the same eth3 as
		// GigabitEthernet1); a user-visible description must beat a bare port label.
		if _, taken := aliases[systemName]; taken && (fromDescription[systemName] || !described) {
			continue
		}
		aliases[systemName] = alias
		fromDescription[systemName] = described
	}

	return aliases, nil
}

func (a *KeeneticRouterSpecificAPI) httpClient() *http.Client {
	if a != nil && a.Client != nil {
		return a.Client
	}
	return newKeeneticHTTPClient()
}

func (a *KeeneticRouterSpecificAPI) tokenPath() string {
	if a != nil && a.TokenPath != "" {
		return a.TokenPath
	}
	return filepath.Join(constant.AppStateDir, keeneticRCITokenFileName)
}

func validateKeeneticRCIToken(raw string) (string, error) {
	token := strings.TrimSuffix(raw, "\r\n")
	if len(token) == len(raw) {
		token = strings.TrimSuffix(raw, "\n")
	}
	if len(token) == 0 || len(token) > keeneticRCITokenMaxBytes {
		return "", ErrInvalidKeeneticRCIToken
	}
	for i := 0; i < len(token); i++ {
		if token[i] < 0x21 || token[i] > 0x7e {
			return "", ErrInvalidKeeneticRCIToken
		}
	}
	return token, nil
}

func (a *KeeneticRouterSpecificAPI) readToken() (string, error) {
	data, err := os.ReadFile(a.tokenPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", errors.New("failed to read keenetic RCI token")
	}
	return validateKeeneticRCIToken(string(data))
}

func (a *KeeneticRouterSpecificAPI) HasToken() bool {
	tok, err := a.readToken()
	return err == nil && tok != ""
}

func (a *KeeneticRouterSpecificAPI) SetToken(raw string) error {
	token, err := validateKeeneticRCIToken(raw)
	if err != nil {
		return err
	}
	p := a.tokenPath()
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create keenetic RCI token dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, keeneticRCITokenFileName+".*")
	if err != nil {
		return fmt.Errorf("create temp keenetic RCI token: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod keenetic RCI token: %w", err)
	}
	if _, err := tmp.WriteString(token); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write keenetic RCI token: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close keenetic RCI token: %w", err)
	}
	if err := os.Rename(tmpPath, p); err != nil {
		return fmt.Errorf("save keenetic RCI token: %w", err)
	}
	cleanup = false
	return nil
}

func (a *KeeneticRouterSpecificAPI) DeleteToken() error {
	if err := os.Remove(a.tokenPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("delete keenetic RCI token: %w", err)
	}
	return nil
}

func (a *KeeneticRouterSpecificAPI) doRCIRequest(ctx context.Context, method, path, contentType string, body []byte) (*http.Response, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	token, err := a.readToken()
	if err != nil {
		return nil, err
	}
	var bodyReader io.Reader
	if body != nil {
		bodyReader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.baseURL()+path, bodyReader)
	if err != nil {
		return nil, fmt.Errorf("build RCI request: %w", err)
	}
	req.Header.Set("User-Agent", "MagiTrickle/"+constant.Version+" (opkg)")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if token != "" {
		// Preserve exact X-NDMA-TKN wire casing (nginx normalizes headers to $http_x_ndma_tkn).
		req.Header[keeneticRCITokenHeader] = []string{token}
	}
	return a.httpClient().Do(req)
}

// GetPolicies queries Keenetic RCI (/rci/show/ip/policy) and returns normalized policies sorted by ID.
func (a *KeeneticRouterSpecificAPI) GetPolicies(ctx context.Context) ([]models.KeeneticPolicy, error) {
	resp, err := a.doRCIRequest(ctx, http.MethodGet, "/rci/show/ip/policy", "", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected policy list status: %s", resp.Status)
	}

	return decodeKeeneticPolicies(resp.Body, keeneticPolicyBodyLimit)
}

// ParseKeeneticPolicies parses and validates the JSON payload of /rci/show/ip/policy.
func ParseKeeneticPolicies(data []byte) ([]models.KeeneticPolicy, error) {
	if len(data) == 0 {
		return nil, errors.New("empty policy response")
	}
	if len(data) > keeneticPolicyBodyLimit {
		return nil, fmt.Errorf("policy response exceeds %d bytes", keeneticPolicyBodyLimit)
	}
	return decodeKeeneticPolicies(bytes.NewReader(data), keeneticPolicyBodyLimit)
}

type limitedErrReader struct {
	r   io.Reader
	rem int64
	err error
}

func (l *limitedErrReader) Read(p []byte) (int, error) {
	if l.rem <= 0 {
		var one [1]byte
		if n, err := l.r.Read(one[:]); n > 0 {
			return 0, l.err
		} else {
			return 0, err
		}
	}
	if int64(len(p)) > l.rem {
		p = p[:l.rem]
	}
	n, err := l.r.Read(p)
	l.rem -= int64(n)
	return n, err
}

// decodeKeeneticPolicies streams /rci/show/ip/policy JSON and skips large unused fields (route4/route6).
func decodeKeeneticPolicies(r io.Reader, maxBytes int64) ([]models.KeeneticPolicy, error) {
	dec := json.NewDecoder(&limitedErrReader{
		r:   r,
		rem: maxBytes,
		err: fmt.Errorf("policy response exceeds %d bytes", maxBytes),
	})

	tok, err := dec.Token()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("empty policy response")
		}
		return nil, fmt.Errorf("decode policy list: %w", err)
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, errors.New("policy response is not a JSON object")
	}

	byID := make(map[string]models.KeeneticPolicy)
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("decode policy list: %w", err)
		}
		id, _ := keyTok.(string)
		if id == "status" {
			return nil, errors.New("RCI returned error status")
		}
		if _, exists := byID[id]; !exists && len(byID) >= keeneticPolicyListLimit {
			return nil, fmt.Errorf("policy list exceeds %d entries", keeneticPolicyListLimit)
		}
		if err := models.ValidateKeeneticPolicyID(id, true); err != nil {
			return nil, fmt.Errorf("invalid policy id %q: %w", id, err)
		}

		policy, err := decodeKeeneticPolicyEntry(dec, id)
		if err != nil {
			return nil, err
		}
		byID[id] = policy
	}

	if _, err := dec.Token(); err != nil {
		return nil, fmt.Errorf("decode policy list: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		if err != nil {
			return nil, fmt.Errorf("decode policy list: %w", err)
		}
		return nil, errors.New("decode policy list: unexpected trailing data")
	}

	policies := make([]models.KeeneticPolicy, 0, len(byID))
	for _, p := range byID {
		policies = append(policies, p)
	}
	sort.Slice(policies, func(i, j int) bool {
		return policies[i].ID < policies[j].ID
	})
	return policies, nil
}

func decodeKeeneticPolicyEntry(dec *json.Decoder, id string) (models.KeeneticPolicy, error) {
	valTok, err := dec.Token()
	if err != nil {
		return models.KeeneticPolicy{}, fmt.Errorf("decode policy %q: %w", id, err)
	}
	if delim, ok := valTok.(json.Delim); !ok || delim != '{' {
		return models.KeeneticPolicy{}, fmt.Errorf("policy %q is not a JSON object", id)
	}

	policy := models.KeeneticPolicy{ID: id, Name: id}
	for dec.More() {
		fieldTok, err := dec.Token()
		if err != nil {
			return models.KeeneticPolicy{}, fmt.Errorf("decode policy %q: %w", id, err)
		}
		field, _ := fieldTok.(string)
		switch field {
		case "description":
			var desc *string
			if err := dec.Decode(&desc); err != nil {
				return models.KeeneticPolicy{}, fmt.Errorf("policy %q has invalid description: %w", id, err)
			}
			policy.Name = id
			if desc != nil {
				s := strings.TrimSpace(*desc)
				if len(s) > keeneticPolicyMaxNameSize {
					return models.KeeneticPolicy{}, fmt.Errorf("policy %q description exceeds %d bytes", id, keeneticPolicyMaxNameSize)
				}
				if s != "" {
					policy.Name = s
				}
			}
		case "mark":
			var rawMark json.RawMessage
			if err := dec.Decode(&rawMark); err != nil {
				return models.KeeneticPolicy{}, fmt.Errorf("policy %q has invalid mark: %w", id, err)
			}
			if bytes.Equal(bytes.TrimSpace(rawMark), []byte("null")) {
				policy.Mark = 0
				policy.Available = false
				continue
			}
			mark, err := parseKeeneticPolicyMark(rawMark)
			if err != nil {
				return models.KeeneticPolicy{}, fmt.Errorf("policy %q has invalid mark: %w", id, err)
			}
			policy.Mark = mark
			policy.Available = true
		default:
			if err := skipJSONValue(dec); err != nil {
				return models.KeeneticPolicy{}, fmt.Errorf("decode policy %q: %w", id, err)
			}
		}
	}
	if _, err := dec.Token(); err != nil {
		return models.KeeneticPolicy{}, fmt.Errorf("decode policy %q: %w", id, err)
	}
	return policy, nil
}

func skipJSONValue(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok || (delim != '{' && delim != '[') {
		return nil
	}
	depth := 1
	for depth > 0 {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		if d, ok := tok.(json.Delim); ok {
			switch d {
			case '{', '[':
				depth++
			case '}', ']':
				depth--
			}
		}
	}
	return nil
}

func parseKeeneticPolicyMark(raw json.RawMessage) (uint32, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return 0, errors.New("empty mark")
	}
	var (
		v   uint64
		err error
	)
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return 0, err
		}
		s = strings.TrimPrefix(strings.TrimPrefix(s, "0x"), "0X")
		if s == "" || len(s) > 8 {
			return 0, fmt.Errorf("invalid hex mark %q", s)
		}
		v, err = strconv.ParseUint(s, 16, 32)
		if err != nil {
			return 0, fmt.Errorf("mark %q out of range", s)
		}
	} else {
		// Accept non-negative integer JSON numbers without fractional part.
		if trimmed[0] < '0' || trimmed[0] > '9' {
			return 0, fmt.Errorf("invalid mark token %q", string(trimmed))
		}
		v, err = strconv.ParseUint(string(trimmed), 10, 32)
		if err != nil {
			return 0, fmt.Errorf("mark %q out of range", string(trimmed))
		}
	}
	// Keenetic CLI/RCI may report 32-bit marks (e.g. fffffd00) while policy matching uses the lower 28 bits.
	masked := uint32(v) & keeneticPolicyMarkMask
	if v != 0 && masked == 0 {
		return 0, fmt.Errorf("mark %s has empty policy bits", string(trimmed))
	}
	return masked, nil
}

func (a *KeeneticRouterSpecificAPI) baseURL() string {
	if a != nil && a.BaseURL != "" {
		return strings.TrimRight(a.BaseURL, "/")
	}
	return keeneticRCIBaseURL
}

func (a *KeeneticRouterSpecificAPI) interfaceList() (map[string]keeneticInterfaceMeta, error) {
	resp, err := a.doRCIRequest(context.Background(), http.MethodGet, "/rci/show/interface", "", nil)
	if err != nil {
		return nil, err
	}

	body, statusCode, err := readLimitedBody(resp, keeneticInterfaceBodyLimit)
	if err != nil {
		return nil, fmt.Errorf("read interface list: %w", err)
	}
	if statusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected interface list status: %d", statusCode)
	}

	var payload map[string]json.RawMessage
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("decode interface list: %w", err)
	}

	interfaces := make(map[string]keeneticInterfaceMeta, len(payload))
	for interfaceID, raw := range payload {
		var meta keeneticInterfaceMeta
		if err := json.Unmarshal(raw, &meta); err != nil {
			continue
		}

		interfaces[interfaceID] = meta
	}

	return interfaces, nil
}

func (a *KeeneticRouterSpecificAPI) interfaceSystemNames(interfaceIDs []string) (map[string]string, error) {
	if len(interfaceIDs) == 0 {
		return map[string]string{}, nil
	}

	requests := make([]keeneticInterfaceSystemNameRequest, len(interfaceIDs))
	for i, interfaceID := range interfaceIDs {
		requests[i].Show.Interface.Name = interfaceID
		requests[i].Show.Interface.SystemName = "yes"
	}

	body, err := json.Marshal(requests)
	if err != nil {
		return nil, fmt.Errorf("encode interface system-name request: %w", err)
	}

	resp, err := a.doRCIRequest(context.Background(), http.MethodPost, "/rci/", "application/json", body)
	if err != nil {
		return nil, err
	}

	respBody, statusCode, err := readLimitedBody(resp, keeneticInterfaceBodyLimit)
	if err != nil {
		return nil, fmt.Errorf("read system-name: %w", err)
	}
	if statusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected system-name status: %d", statusCode)
	}

	var payload []keeneticInterfaceSystemNameResponse
	if err := json.Unmarshal(respBody, &payload); err != nil {
		return nil, fmt.Errorf("decode system-name: %w", err)
	}

	systemNames := make(map[string]string, len(interfaceIDs))
	for i, item := range payload {
		if i >= len(interfaceIDs) {
			break
		}

		systemName := strings.TrimSpace(item.Show.Interface.SystemName)
		if systemName == "" {
			continue
		}

		systemNames[interfaceIDs[i]] = systemName
	}

	return systemNames, nil
}

var keeneticDeviceListReqBody = []byte(`{"show":{"device-list":{"details":"none"}}}`)

type keeneticDeviceListEnvelope struct {
	Show struct {
		DeviceList json.RawMessage `json:"device-list"`
	} `json:"show"`
	Status json.RawMessage `json:"status"`
}

type keeneticHostEntry struct {
	IP         string            `json:"ip"`
	IP6        []json.RawMessage `json:"ip6"`
	Name       string            `json:"name"`
	Hostname   string            `json:"hostname"`
	Registered bool              `json:"registered"`
	Active     bool              `json:"active"`
}

// GetClients queries Keenetic RCI for local network hosts and returns an IP -> display name map.
// Prefers lightweight `show device-list` with `details=none` (KeeneticOS 5.x/NDW4),
// falling back to `show ip hotspot` on older firmware where device-list is unavailable.
func (a *KeeneticRouterSpecificAPI) GetClients(ctx context.Context) (map[string]string, error) {
	resp, err := a.doRCIRequest(ctx, http.MethodPost, "/rci/", "application/json", keeneticDeviceListReqBody)
	if err != nil {
		return nil, err
	}
	body, statusCode, readErr := readLimitedBody(resp, keeneticClientBodyLimit)
	if readErr != nil {
		return nil, fmt.Errorf("read device list: %w", readErr)
	}
	if statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden {
		return nil, fmt.Errorf("unexpected device list status: %d", statusCode)
	}
	if statusCode == http.StatusOK {
		var env keeneticDeviceListEnvelope
		if json.Unmarshal(body, &env) == nil && len(bytes.TrimSpace(env.Status)) == 0 && len(bytes.TrimSpace(env.Show.DeviceList)) > 0 {
			if clients, parseErr := ParseKeeneticClients(env.Show.DeviceList); parseErr == nil {
				return clients, nil
			}
		}
	}

	// Fallback for KeeneticOS versions without `show device-list` (details=none).
	resp, err = a.doRCIRequest(ctx, http.MethodGet, "/rci/show/ip/hotspot", "", nil)
	if err != nil {
		return nil, err
	}
	body, statusCode, readErr = readLimitedBody(resp, keeneticClientBodyLimit)
	if readErr != nil {
		return nil, fmt.Errorf("read hotspot list: %w", readErr)
	}
	if statusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected hotspot list status: %d", statusCode)
	}
	return ParseKeeneticClients(body)
}

func readLimitedBody(resp *http.Response, limit int) ([]byte, int, error) {
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	if len(body) > limit {
		return nil, resp.StatusCode, fmt.Errorf("response exceeds %d bytes", limit)
	}
	return body, resp.StatusCode, nil
}

// ParseKeeneticClients parses the JSON payload of `show device-list` or `show ip hotspot`
// into a normalized IP -> client name map.
func ParseKeeneticClients(data []byte) (map[string]string, error) {
	if len(data) == 0 {
		return nil, errors.New("empty client list response")
	}
	if len(data) > keeneticClientBodyLimit {
		return nil, fmt.Errorf("client list response exceeds %d bytes", keeneticClientBodyLimit)
	}

	var root map[string]json.RawMessage
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, fmt.Errorf("decode client list: %w", err)
	}
	if root == nil {
		return nil, errors.New("client list response is not a JSON object")
	}
	if _, hasStatus := root["status"]; hasStatus {
		return nil, errors.New("RCI returned error status")
	}

	rawHosts, ok := root["host"]
	if !ok || bytes.Equal(bytes.TrimSpace(rawHosts), []byte("null")) {
		return map[string]string{}, nil
	}

	var hosts []keeneticHostEntry
	if err := json.Unmarshal(rawHosts, &hosts); err != nil {
		return nil, fmt.Errorf("decode host entries: %w", err)
	}
	if len(hosts) > keeneticClientListLimit {
		hosts = hosts[:keeneticClientListLimit]
	}

	clients := make(map[string]string, len(hosts))
	ranks := make(map[string]uint8, len(hosts))
	for _, h := range hosts {
		label, fromName := sanitizeKeeneticClientName(h.Name)
		if !fromName {
			var ok bool
			label, ok = sanitizeKeeneticClientName(h.Hostname)
			if !ok {
				continue
			}
		}

		var rank uint8
		if h.Active {
			rank |= 4
		}
		if h.Registered {
			rank |= 2
		}
		if fromName {
			rank |= 1
		}

		recordIP := func(raw string) {
			ip, ok := normalizeKeeneticClientIP(raw)
			if !ok {
				return
			}
			prevRank, exists := ranks[ip]
			if exists && rank <= prevRank {
				return
			}
			if !exists && len(clients) >= keeneticClientListLimit {
				return
			}
			clients[ip] = label
			ranks[ip] = rank
		}

		recordIP(h.IP)
		for _, rawIP6 := range h.IP6 {
			if addr := parseKeeneticIP6Item(rawIP6); addr != "" {
				recordIP(addr)
			}
		}
	}
	return clients, nil
}

func sanitizeKeeneticClientName(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > keeneticClientMaxNameSize {
		return "", false
	}
	for _, r := range s {
		if r < 0x20 || (r >= 0x7f && r <= 0x9f) {
			return "", false
		}
	}
	return s, true
}

func normalizeKeeneticClientIP(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return "", false
	}
	addr = addr.Unmap().WithZone("")
	if !addr.IsValid() || addr.IsUnspecified() {
		return "", false
	}
	return addr.String(), true
}

func parseKeeneticIP6Item(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) == nil {
			return s
		}
		return ""
	}
	if trimmed[0] == '{' {
		var obj struct {
			Address string `json:"address"`
		}
		if json.Unmarshal(trimmed, &obj) == nil {
			return obj.Address
		}
	}
	return ""
}
