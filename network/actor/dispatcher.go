package actor

import (
	"errors"
	"fmt"
	"leaf/log"
)

type ConsumeMode int

const (
	ConsumeSync ConsumeMode = iota
	ConsumeAsync
)

type PlayerIDExtractor func(msg interface{}, userData interface{}) (int64, bool)

type Options struct {
	Shards    int
	QueueSize int
}

type Dispatcher struct {
	shards    []chan func()
	queueSize int
}

func NewDispatcher(opts Options) *Dispatcher {
	shards := opts.Shards
	if shards <= 0 {
		shards = 64
	}
	queueSize := opts.QueueSize
	if queueSize <= 0 {
		queueSize = 1024
	}

	d := &Dispatcher{
		shards:    make([]chan func(), shards),
		queueSize: queueSize,
	}
	for i := 0; i < shards; i++ {
		ch := make(chan func(), queueSize)
		d.shards[i] = ch
		go d.loop(ch)
	}
	return d
}

func (d *Dispatcher) loop(ch <-chan func()) {
	for task := range ch {
		if task == nil {
			continue
		}
		safeCall(task)
	}
}

func (d *Dispatcher) shard(playerID int64) chan func() {
	if len(d.shards) == 0 {
		return nil
	}
	idx := int(playerID % int64(len(d.shards)))
	if idx < 0 {
		idx = -idx
	}
	return d.shards[idx]
}

func (d *Dispatcher) Dispatch(playerID int64, mode ConsumeMode, task func()) error {
	ch := d.shard(playerID)
	if ch == nil {
		return errors.New("actor dispatcher not initialized")
	}

	switch mode {
	case ConsumeAsync:
		select {
		case ch <- func() {
			go safeCall(task)
		}:
			return nil
		default:
			return fmt.Errorf("actor shard queue full (size=%d)", d.queueSize)
		}
	default:
		select {
		case ch <- task:
			return nil
		default:
			return fmt.Errorf("actor shard queue full (size=%d)", d.queueSize)
		}
	}
}

func safeCall(task func()) {
	defer func() {
		if r := recover(); r != nil {
			log.Error("actor task panic: %v", r)
		}
	}()
	task()
}
