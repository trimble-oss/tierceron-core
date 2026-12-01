package mlock

import "sync"

type operationLifetime struct {
	sync.Mutex
	active int
}

func (l *operationLifetime) begin(releasePending func() error) func() error {
	l.Lock()
	l.active++
	l.Unlock()

	var once sync.Once
	var result error
	return func() error {
		once.Do(func() {
			l.Lock()
			defer l.Unlock()
			l.active--
			if l.active == 0 {
				// Keep admission locked until reclamation finishes.
				result = releasePending()
			}
		})
		return result
	}
}
