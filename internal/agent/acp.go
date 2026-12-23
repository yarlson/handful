package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"time"
)

// The Agent Client Protocol (ACP, version 1) is JSON-RPC 2.0 over the engine program's stdin and
// stdout, one message per line. Handful is the client: it sends initialize, the session setup and
// session/prompt, and answers the engine's requests, such as session/request_permission.

// acpMessage is one message that the engine sent: a response to a call of Handful's, a
// notification, or a request with an ID that Handful echoes in its reply.
type acpMessage struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *acpError       `json:"error,omitempty"`
}

// acpOutgoing is one message that Handful sends.
type acpOutgoing struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  any             `json:"params,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *acpError       `json:"error,omitempty"`
}

type acpError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *acpError) Error() string { return e.Message }

// needsSignIn reports whether e is ACP's error -32000: the agent needs a sign-in.
func (e *acpError) needsSignIn() bool { return e.Code == -32000 }

const (
	// maxACPLine bounds one message from the engine; a tool call's output can be large.
	maxACPLine = 16 << 20
)

var (
	errACPSilent = errors.New("the engine sent nothing for too long")
	errACPEnded  = errors.New("the engine program ended")
)

// acpConn is Handful's end of one engine process. Only the turn's goroutine uses it.
type acpConn struct {
	w      io.Writer
	in     <-chan acpMessage
	lastID int
	// silence is how long the engine may send nothing before a call fails with errACPSilent.
	silence time.Duration
	// handle answers the engine's notifications and requests that arrive while a call waits.
	handle func(acpMessage)
	// onCancel, when set, runs once when the call's context ends; the call then waits grace for
	// its response. A call with no onCancel ends at once with the context.
	onCancel func()
	grace    time.Duration
	// stopping is set once onCancel ran, and fires when the grace ends.
	stopping *time.Timer
}

// readACP sends each message that r holds to out until r ends or done closes, then closes out.
// A line that is not JSON is the program's own output, not a message, and is skipped.
func readACP(r io.Reader, out chan<- acpMessage, done <-chan struct{}) {
	defer close(out)
	lines := bufio.NewScanner(r)
	lines.Buffer(make([]byte, 0, 64<<10), maxACPLine)
	for lines.Scan() {
		var m acpMessage
		if json.Unmarshal(lines.Bytes(), &m) != nil {
			continue
		}
		select {
		case out <- m:
		case <-done:
			return
		}
	}
}

func (c *acpConn) send(m acpOutgoing) error {
	m.JSONRPC = "2.0"
	data, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("encode the ACP message %s: %w", m.Method, err)
	}
	if _, err := c.w.Write(append(data, '\n')); err != nil {
		return fmt.Errorf("send %s to the engine: %w", m.Method, err)
	}
	return nil
}

func (c *acpConn) notify(method string, params any) error {
	return c.send(acpOutgoing{Method: method, Params: params})
}

// reply answers the engine's request id with result, or with failure when it is not nil.
func (c *acpConn) reply(id json.RawMessage, result any, failure *acpError) error {
	return c.send(acpOutgoing{ID: id, Result: result, Error: failure})
}

// call sends the request method and waits for its response, which it decodes into result. The
// engine's other messages go to handle meanwhile. An error response is an *acpError.
func (c *acpConn) call(ctx context.Context, method string, params, result any) error {
	c.lastID++
	id := strconv.Itoa(c.lastID)
	if err := c.send(acpOutgoing{ID: json.RawMessage(id), Method: method, Params: params}); err != nil {
		return err
	}
	for {
		m, err := c.next(ctx)
		if err != nil {
			return err
		}
		if m.Method != "" || string(m.ID) != id {
			c.handle(m)
			continue
		}
		if m.Error != nil {
			return m.Error
		}
		if err := json.Unmarshal(m.Result, result); err != nil {
			return fmt.Errorf("read the engine's answer to %s: %w", method, err)
		}
		return nil
	}
}

// next returns the engine's next message.
func (c *acpConn) next(ctx context.Context) (acpMessage, error) {
	silence := time.NewTimer(c.silence)
	defer silence.Stop()
	for {
		stop, expired := ctx.Done(), (<-chan time.Time)(nil)
		if c.stopping != nil {
			stop, expired = nil, c.stopping.C
		}
		select {
		case m, ok := <-c.in:
			if !ok {
				return acpMessage{}, errACPEnded
			}
			return m, nil
		case <-silence.C:
			return acpMessage{}, errACPSilent
		case <-expired:
			return acpMessage{}, context.Cause(ctx)
		case <-stop:
			if c.onCancel == nil {
				return acpMessage{}, context.Cause(ctx)
			}
			c.onCancel()
			c.stopping = time.NewTimer(c.grace)
		}
	}
}
