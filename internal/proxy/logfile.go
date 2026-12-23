package proxy

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	logFileSuffix   = ".jsonl"
	logFlushEvery   = time.Second
	logBufferSize   = 64 << 10
	secondsPerDay   = 24 * 60 * 60
	logFileDateForm = "2006-01-02"
)

// dayLog appends log lines to one file per UTC day, <dir>/2026-12-06.jsonl, and deletes files
// older than the retention. The files live on the host, so the log outlives the container.
// Writes are buffered and reach the file within a second. Lines that cannot be written, as on a
// full disk, stay in the buffer until it is full and are tried again.
type dayLog struct {
	dir        string
	retainDays int
	now        func() time.Time

	mu   sync.Mutex
	day  int64
	file *os.File
	buf  []byte
	stop chan struct{}
	done chan struct{}
}

func openDayLog(dir string, retainDays int) (*dayLog, error) {
	l := &dayLog{dir: dir, retainDays: retainDays, now: time.Now, stop: make(chan struct{}), done: make(chan struct{})}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	l.mu.Lock()
	err := l.rotate(l.now())
	l.mu.Unlock()
	if err != nil {
		return nil, fmt.Errorf("log directory %s is not writable: %w", dir, err)
	}
	go l.flushLoop()
	return l, nil
}

// Write appends whole lines; a line is never split across two days' files.
func (l *dayLog) Write(p []byte) (int, error) {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Unix()/secondsPerDay != l.day {
		if err := l.rotate(now); err != nil {
			return 0, err
		}
	}
	if len(l.buf)+len(p) > logBufferSize {
		if err := l.flush(); err != nil {
			return 0, err
		}
	}
	l.buf = append(l.buf, p...)
	return len(p), nil
}

// flush writes the buffer to the file and keeps what the file did not take. Callers hold l.mu.
func (l *dayLog) flush() error {
	if len(l.buf) == 0 {
		return nil
	}
	n, err := l.file.Write(l.buf)
	l.buf = append(l.buf[:0], l.buf[n:]...)
	return err
}

// rotate opens the file for now's day. Callers hold l.mu.
func (l *dayLog) rotate(now time.Time) error {
	name := filepath.Join(l.dir, now.UTC().Format(logFileDateForm)+logFileSuffix)
	file, err := os.OpenFile(name, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o640)
	if err != nil {
		return err
	}
	if l.file != nil {
		_ = l.flush()
		_ = l.file.Close()
	}
	l.file, l.day = file, now.Unix()/secondsPerDay
	l.expire(now)
	return nil
}

// expire deletes the daily files older than the retention.
func (l *dayLog) expire(now time.Time) {
	if l.retainDays <= 0 {
		return
	}
	oldest := now.UTC().AddDate(0, 0, -l.retainDays).Format(logFileDateForm)
	entries, err := os.ReadDir(l.dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		date, isLog := strings.CutSuffix(entry.Name(), logFileSuffix)
		if _, err := time.Parse(logFileDateForm, date); !isLog || err != nil {
			continue
		}
		if date < oldest {
			_ = os.Remove(filepath.Join(l.dir, entry.Name()))
		}
	}
}

func (l *dayLog) flushLoop() {
	defer close(l.done)
	ticker := time.NewTicker(logFlushEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			l.mu.Lock()
			_ = l.flush()
			l.mu.Unlock()
		case <-l.stop:
			return
		}
	}
}

func (l *dayLog) Close() error {
	close(l.stop)
	<-l.done
	l.mu.Lock()
	defer l.mu.Unlock()
	err := l.flush()
	if closeErr := l.file.Close(); err == nil {
		err = closeErr
	}
	return err
}
