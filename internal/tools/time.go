package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

type TimeTool struct{}

func NewTimeTool() *TimeTool {
	return &TimeTool{}
}

func (t *TimeTool) Name() string {
	return "get_time"
}

func (t *TimeTool) Description() string {
	return "Returns the current local system date and time. Optionally accepts an IANA timezone (e.g., 'UTC', 'America/New_York')."
}

func (t *TimeTool) Schema() ParametersSchema {
	return NewObjectSchema(map[string]Property{
		"timezone": {
			Type:        "string",
			Description: "Optional IANA timezone name. Defaults to local system time if omitted.",
		},
	})
}

type timeArgs struct {
	Timezone string `json:"timezone"`
}

func (t *TimeTool) Execute(ctx context.Context, rawArgs json.RawMessage) Result {
	if err := ctx.Err(); err != nil {
		return Result{Content: fmt.Sprintf("execution cancelled: %v", err), IsError: true}
	}

	var args timeArgs
	// Ollama may pass empty bytes, null, or "{}" when no arguments are supplied.
	if len(rawArgs) > 0 && string(rawArgs) != "null" {
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return Result{
				Content: fmt.Sprintf("invalid arguments for get_time: %v", err),
				IsError: true,
			}
		}
	}

	now := time.Now()
	if args.Timezone != "" {
		loc, err := time.LoadLocation(args.Timezone)
		if err != nil {
			return Result{
				Content: fmt.Sprintf("invalid timezone %q: %v", args.Timezone, err),
				IsError: true,
			}
		}
		now = now.In(loc)
	}

	return Result{
		Content: now.Format("2006-01-02 15:04:05 MST"),
		IsError: false,
	}
}
