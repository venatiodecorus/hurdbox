package state

import (
	"fmt"
	"net"
	"sync"
)

// PortAllocator reserves dynamically selected loopback TCP ports.
type PortAllocator struct {
	mu        sync.Mutex
	used      map[int]string
	allocated map[string]map[int]bool
}

func NewPortAllocator() *PortAllocator {
	return &PortAllocator{used: map[int]string{}, allocated: map[string]map[int]bool{}}
}

// Restore records a port used by an adopted cell.
func (a *PortAllocator) Restore(owner string, port int) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if current, ok := a.used[port]; ok && current != owner {
		return fmt.Errorf("port %d is already reserved by %s", port, current)
	}
	a.used[port] = owner
	if a.allocated[owner] == nil {
		a.allocated[owner] = map[int]bool{}
	}
	a.allocated[owner][port] = true
	return nil
}

func (a *PortAllocator) Allocate(owner string, first, last int) (int, error) {
	if first <= 0 || last < first || last > 65535 {
		return 0, fmt.Errorf("invalid port range %d-%d", first, last)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for port := first; port <= last; port++ {
		if _, reserved := a.used[port]; reserved {
			continue
		}
		listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			continue
		}
		_ = listener.Close()
		a.used[port] = owner
		if a.allocated[owner] == nil {
			a.allocated[owner] = map[int]bool{}
		}
		a.allocated[owner][port] = true
		return port, nil
	}
	return 0, fmt.Errorf("no free ports in range %d-%d", first, last)
}

func (a *PortAllocator) Release(owner string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for port := range a.allocated[owner] {
		if a.used[port] == owner {
			delete(a.used, port)
		}
	}
	delete(a.allocated, owner)
}
