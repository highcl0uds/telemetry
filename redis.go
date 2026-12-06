package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"
)

type redisStore struct {
	address, password string
	snapshotOnly      bool
	conn              net.Conn
	reader            *bufio.Reader
}

const claimSample = `
local old = redis.call('GET', KEYS[2])
if old then return old end
local history = redis.call('LRANGE', KEYS[1], 0, -1)
local snapshot = table.concat(history, ',')
redis.call('SET', KEYS[2], 'S' .. snapshot, 'EX', 60)
redis.call('RPUSH', KEYS[1], ARGV[1])
redis.call('LTRIM', KEYS[1], -tonumber(ARGV[2]), -1)
return 'N' .. snapshot
`

const finishSample = `
if redis.call('GET', KEYS[1]) == ARGV[1] then
  redis.call('SET', KEYS[1], ARGV[2], 'KEEPTTL')
end
return 'OK'
`

func (s *redisStore) close() {
	if s.conn != nil {
		s.conn.Close()
		s.conn = nil
	}
}

func (s *redisStore) connect(ctx context.Context) error {
	deadline := time.Now().Add(2 * time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	if s.conn != nil {
		return s.conn.SetDeadline(deadline)
	}
	conn, err := (&net.Dialer{Deadline: deadline}).DialContext(ctx, "tcp", s.address)
	if err != nil {
		return err
	}
	s.conn, s.reader = conn, bufio.NewReader(conn)
	if err := conn.SetDeadline(deadline); err != nil {
		return err
	}
	if s.password != "" {
		_, err = s.command("AUTH", s.password)
	}
	return err
}

func (s *redisStore) command(args ...string) (string, error) {
	var request strings.Builder
	fmt.Fprintf(&request, "*%d\r\n", len(args))
	for _, arg := range args {
		fmt.Fprintf(&request, "$%d\r\n%s\r\n", len(arg), arg)
	}
	if _, err := io.WriteString(s.conn, request.String()); err != nil {
		return "", err
	}
	line, err := s.reader.ReadString('\n')
	if err != nil {
		return "", err
	}
	if len(line) < 3 || !strings.HasSuffix(line, "\r\n") {
		return "", fmt.Errorf("invalid Redis reply")
	}
	value := line[1 : len(line)-2]
	switch line[0] {
	case '+':
		return value, nil
	case '-':
		return "", fmt.Errorf("Redis: %s", value)
	case '$':
		n, err := strconv.Atoi(value)
		if err != nil || n < 0 || n > 65536 {
			return "", fmt.Errorf("invalid Redis bulk length")
		}
		buf := make([]byte, n+2)
		if _, err = io.ReadFull(s.reader, buf); err != nil {
			return "", err
		}
		if string(buf[n:]) != "\r\n" {
			return "", fmt.Errorf("invalid Redis bulk ending")
		}
		return string(buf[:n]), nil
	default:
		return "", fmt.Errorf("unexpected Redis reply")
	}
}

func (s *redisStore) process(ctx context.Context, event sample) (out outcome, err error) {
	defer func() {
		if err != nil {
			s.close()
		}
	}()
	if err = s.connect(ctx); err != nil {
		return out, err
	}
	event.Timestamp = event.Timestamp.UTC()
	raw, err := json.Marshal(event)
	if err != nil {
		return out, err
	}
	key := fmt.Sprintf("telemetry:event:%x", sha256.Sum256(raw))
	reply, err := s.command("EVAL", claimSample, "2", "telemetry:window", key, strconv.FormatUint(uint64(*event.RPS), 10), strconv.Itoa(windowSize))
	if err != nil {
		return out, err
	}
	if len(reply) == 0 {
		return out, fmt.Errorf("empty sample reply")
	}
	switch reply[0] {
	case 'R':
		out.cacheHit = true
		out.data = json.RawMessage(reply[1:])
		return out, nil
	case 'N', 'S':
	default:
		return out, fmt.Errorf("unknown sample reply")
	}
	snapshot := reply[1:]
	var history []float64
	if snapshot != "" {
		for _, field := range strings.Split(snapshot, ",") {
			v, err := strconv.ParseUint(field, 10, 32)
			if err != nil {
				return out, err
			}
			history = append(history, float64(v))
		}
	}
	out.result = analyze(event, history)
	out.fresh = reply[0] == 'N'
	out.data, err = json.Marshal(out.result)
	if err != nil {
		return out, err
	}
	if s.snapshotOnly {
		return out, nil
	}
	_, err = s.command("EVAL", finishSample, "1", key, "S"+snapshot, "R"+string(out.data))
	return out, err
}
