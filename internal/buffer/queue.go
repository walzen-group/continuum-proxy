package buffer

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/walzen-group/continuum-proxy/internal/store"
	"github.com/walzen-group/continuum-proxy/protocol"
)

type Queue struct {
	mu           sync.Mutex
	dir, machine string
	last         uint64
	keys         map[string]bool
	files        []string
	wake         chan struct{}
}

func Open(root, machine string) (*Queue, error) {
	q := &Queue{dir: filepath.Join(root, "state", "buffer"), machine: machine, keys: make(map[string]bool), wake: make(chan struct{}, 1)}
	if err := os.MkdirAll(q.dir, 0700); err != nil {
		return nil, err
	}
	files, err := os.ReadDir(q.dir)
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		name := f.Name()
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		seq, key, ok := strings.Cut(name, "-")
		n, err := strconv.ParseUint(seq, 10, 64)
		if !ok || err != nil || len(seq) != 20 || len(key) != 69 {
			return nil, fmt.Errorf("invalid buffer file %s", name)
		}
		q.last = n
		q.files = append(q.files, name)
		q.keys[key] = true
	}
	return q, nil
}

func (q *Queue) Changed() <-chan struct{} { return q.wake }

func (q *Queue) Put(p protocol.Payload) error {
	var key string
	switch v := p.(type) {
	case protocol.UsageEntry:
		key = v.IdempotencyKey
	case protocol.MeterSnapshot:
		key = v.IdempotencyKey
	case *protocol.UsageEntry:
		return q.Put(*v)
	case *protocol.MeterSnapshot:
		return q.Put(*v)
	default:
		return errors.New("not telemetry")
	}
	data, err := protocol.Encode(key, q.machine, time.Now().UTC(), p)
	if err != nil {
		return err
	}
	suffix := fmt.Sprintf("%x.json", sha256.Sum256([]byte(key)))
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.keys[suffix] {
		return nil
	}
	q.last++
	file := fmt.Sprintf("%020d-%s", q.last, suffix)
	if err := store.Write(filepath.Join(q.dir, file), data); err != nil {
		return err
	}
	q.files = append(q.files, file)
	q.keys[suffix] = true
	select {
	case q.wake <- struct{}{}:
	default:
	}
	return nil
}

func (q *Queue) Head() (string, protocol.Payload, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.files) == 0 {
		return "", nil, nil
	}
	file := q.files[0]
	b, err := os.ReadFile(filepath.Join(q.dir, file))
	if err != nil {
		return "", nil, err
	}
	env, p, err := protocol.Decode(b)
	if err != nil {
		return "", nil, err
	}
	if env.MachineID != q.machine || env.Type != protocol.TypeUsageEntry && env.Type != protocol.TypeMeterSnapshot {
		return "", nil, errors.New("unexpected buffered frame or machine")
	}
	return file, p, nil
}

func (q *Queue) Ack(file string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.files) == 0 || file != q.files[0] {
		return errors.New("ack out of order")
	}
	if err := os.Remove(filepath.Join(q.dir, file)); err != nil {
		return err
	}
	q.files = q.files[1:]
	_, key, _ := strings.Cut(file, "-")
	delete(q.keys, key)
	return store.Sync(q.dir)
}
