package proxy

import (
	"bufio"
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
// Writes are buffered and reach the file within a second.
type dayLog struct {
	dir        string
	retainDays int
	now        func() time.Time

	mu   sync.Mutex
	day  int64
	file *os.File
	buf  *bufio.Writer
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
	return l.buf.Write(p)
}

// rotate opens the file for now's day. Callers hold l.mu.
func (l *dayLog) rotate(now time.Time) error {
	name := filepath.Join(l.dir, now.UTC().Format(logFileDateForm)+logFileSuffix)
	file, err := os.OpenFile(name, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o640)
	if err != nil {
		return err
	}
	if l.file != nil {
		_ = l.buf.Flush()
		_ = l.file.Close()
	}
	l.file, l.day = file, now.Unix()/secondsPerDay
	if l.buf == nil {
		l.buf = bufio.NewWriterSize(file, logBufferSize)
	} else {
		l.buf.Reset(file)
	}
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
			_ = l.buf.Flush()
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
	err := l.buf.Flush()
	if closeErr := l.file.Close(); err == nil {
		err = closeErr
	}
	return err
}
