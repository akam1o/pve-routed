package events

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"
)

// QMPEvent is an asynchronous QEMU event.
type QMPEvent struct {
	Name string         `json:"event"`
	Data map[string]any `json:"data,omitempty"`
}

type qmpError struct {
	Class string `json:"class"`
	Desc  string `json:"desc"`
}

type qmpResponse struct {
	Return json.RawMessage `json:"return"`
	Error  *qmpError       `json:"error"`
}

// QMPClient is a read-mostly QMP client using newline-delimited JSON.
type QMPClient struct {
	conn net.Conn
	dec  *json.Decoder

	writeMu sync.Mutex
	mu      sync.Mutex
	nextID  int
	pending map[string]chan qmpResponse

	events chan QMPEvent
	closed chan struct{}
	once   sync.Once

	errMu   sync.Mutex
	readErr error
}

// DialQMP connects to a QMP Unix socket and consumes the greeting.
func DialQMP(ctx context.Context, socketPath string) (*QMPClient, error) {
	d := net.Dialer{Timeout: 3 * time.Second}
	conn, err := d.DialContext(ctx, "unix", socketPath)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bufio.NewReader(conn))
	var greeting map[string]json.RawMessage
	if err := dec.Decode(&greeting); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("read QMP greeting: %w", err)
	}
	if _, ok := greeting["QMP"]; !ok {
		_ = conn.Close()
		return nil, errors.New("unexpected QMP greeting")
	}
	c := &QMPClient{
		conn: conn, dec: dec,
		pending: map[string]chan qmpResponse{},
		events:  make(chan QMPEvent, 256),
		closed:  make(chan struct{}),
	}
	go c.readLoop()
	return c, nil
}

func (c *QMPClient) readLoop() {
	defer close(c.events)
	defer close(c.closed)
	for {
		var raw map[string]json.RawMessage
		if err := c.dec.Decode(&raw); err != nil {
			c.setReadErr(err)
			return
		}
		if evRaw, ok := raw["event"]; ok {
			var ev QMPEvent
			if err := json.Unmarshal(evRaw, &ev.Name); err == nil {
				if data, ok := raw["data"]; ok {
					_ = json.Unmarshal(data, &ev.Data)
				}
				select {
				case c.events <- ev:
				default:
				}
			}
			continue
		}
		idRaw, hasID := raw["id"]
		if !hasID {
			continue
		}
		var id string
		if err := json.Unmarshal(idRaw, &id); err != nil {
			continue
		}
		var resp qmpResponse
		if r, ok := raw["return"]; ok {
			resp.Return = r
		}
		if e, ok := raw["error"]; ok {
			var qe qmpError
			if err := json.Unmarshal(e, &qe); err == nil {
				resp.Error = &qe
			}
		}
		c.mu.Lock()
		ch := c.pending[id]
		delete(c.pending, id)
		c.mu.Unlock()
		if ch != nil {
			ch <- resp
		}
	}
}

func (c *QMPClient) setReadErr(err error) {
	c.errMu.Lock()
	if c.readErr == nil {
		c.readErr = err
	}
	c.errMu.Unlock()
}

func (c *QMPClient) readError() error {
	c.errMu.Lock()
	defer c.errMu.Unlock()
	if c.readErr == nil {
		return errors.New("QMP connection closed")
	}
	return c.readErr
}

func (c *QMPClient) call(ctx context.Context, execute string, arguments any) (json.RawMessage, error) {
	c.mu.Lock()
	c.nextID++
	id := fmt.Sprintf("pve-routed-%d", c.nextID)
	ch := make(chan qmpResponse, 1)
	c.pending[id] = ch
	c.mu.Unlock()

	req := map[string]any{"execute": execute, "id": id}
	if arguments != nil {
		req["arguments"] = arguments
	}
	b, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	c.writeMu.Lock()
	_, err = c.conn.Write(append(b, '\n'))
	c.writeMu.Unlock()
	if err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, err
	}
	select {
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, ctx.Err()
	case <-c.closed:
		return nil, c.readError()
	case resp := <-ch:
		if resp.Error != nil {
			return nil, fmt.Errorf("QMP %s: %s: %s", execute, resp.Error.Class, resp.Error.Desc)
		}
		return resp.Return, nil
	}
}

// Capabilities negotiates QMP capabilities.
func (c *QMPClient) Capabilities(ctx context.Context) error {
	_, err := c.call(ctx, "qmp_capabilities", nil)
	return err
}

// QueryStatus returns the QEMU RunState string.
func (c *QMPClient) QueryStatus(ctx context.Context) (string, error) {
	raw, err := c.call(ctx, "query-status", nil)
	if err != nil {
		return "", err
	}
	var st struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return "", err
	}
	return st.Status, nil
}

// Events returns asynchronous QMP events.
func (c *QMPClient) Events() <-chan QMPEvent { return c.events }

// Close closes the connection.
func (c *QMPClient) Close() error {
	var err error
	c.once.Do(func() { err = c.conn.Close() })
	return err
}
