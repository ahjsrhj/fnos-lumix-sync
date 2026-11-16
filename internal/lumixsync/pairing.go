package lumixsync

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const clientIDPrefix = "4D454930-0100-1000-8001-"

type Client struct {
	base *url.URL
	http *http.Client
}

func NewClient(base string, transport *http.Client) (*Client, error) {
	parsed, err := url.Parse(base)
	if err != nil || parsed.Scheme != "http" || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || (parsed.Path != "" && parsed.Path != "/") {
		return nil, errors.New("camera address must be an HTTP origin")
	}
	if transport == nil {
		transport = &http.Client{Timeout: 6 * time.Second}
	}
	client := *transport
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{base: parsed, http: &client}, nil
}

func NewClientID() (string, error) {
	var seed [6]byte
	if _, err := rand.Read(seed[:]); err != nil {
		return "", err
	}
	return clientIDPrefix + strings.ToUpper(hex.EncodeToString(seed[:])), nil
}

func encodeValue(value string, key uint32) string {
	data := []byte(value)
	for len(data)%4 != 0 {
		data = append(data, 0xff)
	}
	result := make([]byte, len(data))
	for offset := 0; offset < len(data); offset += 4 {
		binary.LittleEndian.PutUint32(result[offset:offset+4], binary.BigEndian.Uint32(data[offset:offset+4])^key)
	}
	return hex.EncodeToString(result)
}

type Pairing struct {
	client     *Client
	key        uint32
	id         string
	name       string
	cameraName string
}

type PairingResult struct {
	State   string
	Message string
	Session string
}

func (client *Client) Begin(ctx context.Context, id, name, cameraName string) (*Pairing, error) {
	if !strings.HasPrefix(id, clientIDPrefix) || len(id) != len(clientIDPrefix)+12 {
		return nil, errors.New("invalid client ID")
	}
	if _, err := hex.DecodeString(id[len(clientIDPrefix):]); err != nil {
		return nil, errors.New("invalid client ID")
	}
	if name == "" || len(name) > 64 {
		return nil, errors.New("invalid client name")
	}
	for _, char := range name {
		if char < 0x20 || char > 0x7e {
			return nil, errors.New("client name must be printable ASCII")
		}
	}
	body, err := client.get(ctx, url.Values{"mode": {"accctrl"}, "type": {"req_acc_g"}}, "")
	if err != nil {
		return nil, err
	}
	fields := strings.Split(strings.TrimSpace(body), ",")
	if len(fields) < 2 || fields[0] != "ok" {
		return nil, errors.New("camera did not provide a pairing key")
	}
	key, err := strconv.ParseUint(strings.TrimSpace(fields[1]), 16, 32)
	if err != nil {
		return nil, errors.New("invalid camera pairing key")
	}
	return &Pairing{client: client, key: uint32(key), id: id, name: name, cameraName: cameraName}, nil
}

func normalizePairingFields(response, cameraName string) []string {
	fields := strings.Split(strings.TrimSpace(response), ",")
	if len(fields) < 4 || cameraName == "" || strings.EqualFold(fields[1], cameraName) {
		return fields
	}
	name := fields[1]
	for index := 2; index < len(fields)-2; index++ {
		name += "," + fields[index]
		if strings.EqualFold(name, cameraName) {
			normalized := []string{fields[0], name, fields[index+1], fields[index+2]}
			if index+3 < len(fields) {
				normalized = append(normalized, fields[index+3])
			}
			return normalized
		}
	}
	return fields
}

func (pairing *Pairing) Poll(ctx context.Context) (PairingResult, error) {
	body, err := pairing.client.get(ctx, url.Values{"mode": {"accctrl"}, "type": {"req_acc_e"}, "value": {encodeValue(pairing.id, pairing.key)}, "value2": {encodeValue(pairing.name, pairing.key)}}, "")
	if err != nil {
		return PairingResult{}, err
	}
	fields := normalizePairingFields(body, pairing.cameraName)
	switch fields[0] {
	case "ok":
		var session string
		if len(fields) >= 5 {
			session = fields[4]
		} else if len(fields) == 2 {
			session = fields[1]
		}
		if session == "" {
			return PairingResult{}, errors.New("camera returned an empty session")
		}
		return PairingResult{State: "connected", Session: session}, nil
	case "ok_under_research":
		if len(fields) < 2 {
			return PairingResult{}, errors.New("camera returned an invalid confirmation response")
		}
		return PairingResult{State: "awaiting_confirmation", Message: fields[1]}, nil
	case "ok_under_research_no_msg":
		return PairingResult{State: "pending"}, nil
	default:
		return PairingResult{}, errors.New("camera rejected pairing")
	}
}

func (client *Client) GetState(ctx context.Context, session string) (string, error) {
	if session == "" || strings.ContainsAny(session, "\r\n") {
		return "", errors.New("invalid session")
	}
	body, err := client.get(ctx, url.Values{"mode": {"getstate"}}, session)
	if err != nil {
		return "", err
	}
	var state struct {
		Result string `xml:"result"`
	}
	if xml.Unmarshal([]byte(body), &state) != nil || strings.TrimSpace(state.Result) != "ok" {
		return "", errors.New("camera rejected state request")
	}
	return body, nil
}

func (client *Client) EnterPlayback(ctx context.Context, session string) error {
	if session == "" || strings.ContainsAny(session, "\r\n") {
		return errors.New("invalid session")
	}
	body, err := client.get(ctx, url.Values{"mode": {"camcmd"}, "value": {"playmode"}}, session)
	if err != nil {
		return err
	}
	var reply struct {
		Result string `xml:"result"`
	}
	if xml.Unmarshal([]byte(body), &reply) != nil || strings.TrimSpace(reply.Result) != "ok" {
		return errors.New("camera rejected playback mode")
	}
	return nil
}

func (client *Client) get(ctx context.Context, values url.Values, session string) (string, error) {
	endpoint := *client.base
	endpoint.Path = "/cam.cgi"
	endpoint.RawQuery = values.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return "", errors.New("cannot create camera request")
	}
	request.Header.Set("User-Agent", "LUMIX Sync")
	if session != "" {
		request.Header.Set("X-SESSION_ID", session)
	}
	response, err := client.http.Do(request)
	if err != nil {
		return "", errors.New("camera request failed")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("camera returned HTTP %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 65537))
	if err != nil || len(body) > 65536 {
		return "", errors.New("invalid camera response")
	}
	return string(body), nil
}
