package sandbox

import "time"

// Usage is what the processes of one Process take from the machine now.
type Usage struct {
	// MemoryBytes is memory nobody else could have: anonymous pages, those
	// swapped out included. Page cache is not counted.
	MemoryBytes uint64
	// WrittenBytes is what they wrote to disks since they started.
	WrittenBytes uint64
	// Commands are what the program was made to start, such as the commands of
	// an agent's shell tool, each with everything it started itself.
	Commands []Command
}

// Command is something the sandboxed program started in a process group of
// its own. What shares the program's group is taken for a part of it.
type Command struct {
	// Name is the program and, for tools with subcommands, the first of them:
	// "go test". Never more, because arguments can hold secrets.
	Name string
	// Key tells it from every other command since the machine started.
	Key         string
	CPU         time.Duration
	MemoryBytes uint64

	pids []pidStart
}

type pidStart struct {
	pid   int
	start uint64
}
