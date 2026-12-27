// SPDX-License-Identifier: Apache-2.0
package harness

import (
	"bufio"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // RFC 6455 handshake digest, not a security use
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// WSClient is a minimal hand-rolled RFC 6455 client (text frames, ping,
// close) for the notification stream, so the harness imports no WebSocket
// library the daemon also uses.
type WSClient struct {
	conn net.Conn
	br   *bufio.Reader
}

// WSCloseError is returned by ReadText when the server closed the stream.
type WSCloseError struct {
	Code   int
	Reason string
}

func (e *WSCloseError) Error() string {
	return fmt.Sprintf("websocket closed: %d %s", e.Code, e.Reason)
}

const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

// DialWS opens a WebSocket to baseURL+pathAndQuery with a bearer token
// (none when empty) and extra headers. When the server refuses the upgrade
// it returns the HTTP status and an error.
func DialWS(baseURL, pathAndQuery, token string, header http.Header) (*WSClient, int, error) {
	u, err := url.Parse(baseURL)
	if err != nil {
		return nil, 0, err
	}
	conn, err := net.DialTimeout("tcp", u.Host, 5*time.Second)
	if err != nil {
		return nil, 0, err
	}
	return UpgradeWS(conn, u.Host, pathAndQuery, token, header)
}

// UpgradeWS is DialWS on a connection the caller opened, for example with a
// client certificate. It closes conn when it fails.
func UpgradeWS(conn net.Conn, host, pathAndQuery, token string, header http.Header) (*WSClient, int, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		conn.Close()
		return nil, 0, err
	}
	key := base64.StdEncoding.EncodeToString(raw)
	var b strings.Builder
	fmt.Fprintf(&b, "GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n", pathAndQuery, host)
	fmt.Fprintf(&b, "Sec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n", key)
	if token != "" {
		fmt.Fprintf(&b, "Authorization: Bearer %s\r\n", token)
	}
	for k, vs := range header {
		for _, v := range vs {
			fmt.Fprintf(&b, "%s: %s\r\n", k, v)
		}
	}
	b.WriteString("\r\n")
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(conn, b.String()); err != nil {
		conn.Close()
		return nil, 0, err
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		conn.Close()
		return nil, 0, err
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		conn.Close()
		return nil, resp.StatusCode, fmt.Errorf("upgrade refused: %d %s", resp.StatusCode, body)
	}
	sum := sha1.Sum([]byte(key + wsGUID)) //nolint:gosec // RFC 6455
	if resp.Header.Get("Sec-WebSocket-Accept") != base64.StdEncoding.EncodeToString(sum[:]) {
		conn.Close()
		return nil, resp.StatusCode, errors.New("bad Sec-WebSocket-Accept")
	}
	_ = conn.SetDeadline(time.Time{})
	return &WSClient{conn: conn, br: br}, resp.StatusCode, nil
}

// ReadText returns the next text message, answering pings. It fails after
// timeout, or with a *WSCloseError when the server closed the stream.
func (c *WSClient) ReadText(timeout time.Duration) ([]byte, error) {
	_ = c.conn.SetReadDeadline(time.Now().Add(timeout))
	var msg []byte
	for {
		fin, op, payload, err := c.readFrame()
		if err != nil {
			return nil, err
		}
		switch op {
		case 0x8: // close
			ce := &WSCloseError{Code: 1005}
			if len(payload) >= 2 {
				ce.Code = int(binary.BigEndian.Uint16(payload))
				ce.Reason = string(payload[2:])
			}
			_ = c.writeFrame(0x8, payload)
			return nil, ce
		case 0x9: // ping
			if err := c.writeFrame(0xA, payload); err != nil {
				return nil, err
			}
			continue
		case 0xA: // pong
			continue
		}
		msg = append(msg, payload...)
		if fin {
			return msg, nil
		}
	}
}

func (c *WSClient) readFrame() (fin bool, op byte, payload []byte, err error) {
	var h [2]byte
	if _, err = io.ReadFull(c.br, h[:]); err != nil {
		return
	}
	fin, op = h[0]&0x80 != 0, h[0]&0x0F
	n := uint64(h[1] & 0x7F)
	switch n {
	case 126:
		var ext [2]byte
		if _, err = io.ReadFull(c.br, ext[:]); err != nil {
			return
		}
		n = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err = io.ReadFull(c.br, ext[:]); err != nil {
			return
		}
		n = binary.BigEndian.Uint64(ext[:])
	}
	if n > 1<<24 {
		err = fmt.Errorf("frame too large: %d", n)
		return
	}
	var mask [4]byte
	masked := h[1]&0x80 != 0
	if masked {
		if _, err = io.ReadFull(c.br, mask[:]); err != nil {
			return
		}
	}
	payload = make([]byte, n)
	if _, err = io.ReadFull(c.br, payload); err != nil {
		return
	}
	if masked {
		for i := range payload {
			payload[i] ^= mask[i%4]
		}
	}
	return
}

// WriteText sends a text message.
func (c *WSClient) WriteText(data []byte) error { return c.writeFrame(0x1, data) }

func (c *WSClient) writeFrame(op byte, payload []byte) error {
	frame := []byte{0x80 | op}
	n := len(payload)
	switch {
	case n < 126:
		frame = append(frame, 0x80|byte(n))
	case n <= 0xFFFF:
		frame = append(frame, 0x80|126, byte(n>>8), byte(n))
	default:
		frame = append(frame, 0x80|127)
		frame = binary.BigEndian.AppendUint64(frame, uint64(n))
	}
	var mask [4]byte
	if _, err := rand.Read(mask[:]); err != nil {
		return err
	}
	frame = append(frame, mask[:]...)
	for i, b := range payload {
		frame = append(frame, b^mask[i%4])
	}
	_ = c.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	_, err := c.conn.Write(frame)
	return err
}

// Close sends a normal close frame and closes the connection.
func (c *WSClient) Close() {
	_ = c.writeFrame(0x8, []byte{0x03, 0xE8})
	_ = c.conn.Close()
}
