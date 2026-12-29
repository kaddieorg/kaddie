package render

import "fmt"

// Limit names one limit of a render, as the configuration file does.
type Limit string

const (
	LimitTimeout     Limit = "timeout"
	LimitMemory      Limit = "memory"
	LimitOutputBytes Limit = "outputBytes"
	LimitObjects     Limit = "objects"
)

// LimitError says that a render was cut off.
type LimitError struct{ Limit Limit }

func (e *LimitError) Error() string {
	return fmt.Sprintf("the render went over the sandbox's %s limit", e.Limit)
}

// Limits bound what Render returns. Its host bounds time and memory.
type Limits struct {
	// OutputBytes is for what the tool prints, or the files of a Plain path.
	OutputBytes int64
	Objects     int
}
