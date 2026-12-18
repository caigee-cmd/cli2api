package stream

import (
	"errors"
	"strings"
)

// ParseFrame extracts event name and joined data lines from one SSE frame.
func ParseFrame(lines []string) (eventName, data string) {
	eventName = "message"
	dataLines := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimSuffix(line, "\r")
		if strings.HasPrefix(line, "event:") {
			eventName = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			if eventName == "" {
				eventName = "message"
			}
			continue
		}
		if strings.HasPrefix(line, "data:") {
			value := strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " ")
			dataLines = append(dataLines, value)
		}
	}
	return eventName, strings.Join(dataLines, "\n")
}

// IsClientDisconnect reports whether err is a WriteError (client gone).
func IsClientDisconnect(err error) bool {
	var writeErr *WriteError
	return errors.As(err, &writeErr)
}
