package tasks

import (
	"errors"
	"time"
)

const messageRateWindow = time.Minute

var (
	ErrMessageQueueFull   = errors.New("tasks: recipient A2A queue full; retry after recipient makes progress")
	ErrMessageRateLimited = errors.New("tasks: sender/recipient A2A rate limit reached; retry after one minute")
)
