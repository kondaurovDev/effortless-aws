package deploy

import (
	"fmt"
	"regexp"
	"strconv"
)

// Config is a handler's extracted config: JSON-shaped values keyed by the
// option name.
type Config map[string]any

// String is the option as a string, "" when absent or not a string.
func (c Config) String(key string) string {
	s, _ := c[key].(string)
	return s
}

// Number is the option as a number.
func (c Config) Number(key string) (float64, bool) {
	n, ok := c[key].(float64)
	return n, ok
}

// Int is the option as an int, or the fallback.
func (c Config) Int(key string, fallback int) int {
	if n, ok := c.Number(key); ok {
		return int(n)
	}
	return fallback
}

// Bool is the option as a bool, or the fallback.
func (c Config) Bool(key string, fallback bool) bool {
	if b, ok := c[key].(bool); ok {
		return b
	}
	return fallback
}

// Map is a nested object option, nil when absent.
func (c Config) Map(key string) Config {
	if m, ok := c[key].(map[string]any); ok {
		return Config(m)
	}
	return nil
}

// Strings is a list-of-strings option.
func (c Config) Strings(key string) []string {
	list, ok := c[key].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// Has says the option is present.
func (c Config) Has(key string) bool {
	_, ok := c[key]
	return ok
}

// Domain resolves a `domain` option that is a string or a per-stage map.
func (c Config) Domain(stage string) string {
	if s := c.String("domain"); s != "" {
		return s
	}
	if m := c.Map("domain"); m != nil {
		return m.String(stage)
	}
	return ""
}

var durationRe = regexp.MustCompile(`^(\d+(?:\.\d+)?)(s|m|h|d)$`)

// ToSeconds reads a Duration: a number of seconds, or "30s", "5m", "2h",
// "1d".
func ToSeconds(v any) (int, error) {
	switch d := v.(type) {
	case float64:
		return int(d), nil
	case int:
		return d, nil
	case string:
		m := durationRe.FindStringSubmatch(d)
		if m == nil {
			return 0, fmt.Errorf("invalid duration: %q", d)
		}
		n, _ := strconv.ParseFloat(m[1], 64)
		switch m[2] {
		case "d":
			n *= 86400
		case "h":
			n *= 3600
		case "m":
			n *= 60
		}
		return int(n), nil
	}
	return 0, fmt.Errorf("invalid duration: %v", v)
}

// Seconds is a duration option, or the fallback when absent; an invalid one
// is an error.
func (c Config) Seconds(key string, fallback int) (int, error) {
	v, ok := c[key]
	if !ok || v == nil {
		return fallback, nil
	}
	return ToSeconds(v)
}

// LambdaOptions are the `lambda` section every Lambda-backed handler may
// carry.
type LambdaOptions struct {
	// Memory in MB; 0 means the default.
	Memory int
	// Timeout in seconds; 0 means the default.
	Timeout     int
	Permissions []string
}

// Lambda reads the `lambda` section.
func (c Config) Lambda() (LambdaOptions, error) {
	var out LambdaOptions
	l := c.Map("lambda")
	if l == nil {
		return out, nil
	}
	out.Memory = l.Int("memory", 0)
	timeout, err := l.Seconds("timeout", 0)
	if err != nil {
		return out, fmt.Errorf("lambda.timeout: %w", err)
	}
	out.Timeout = timeout
	out.Permissions = l.Strings("permissions")
	return out, nil
}
