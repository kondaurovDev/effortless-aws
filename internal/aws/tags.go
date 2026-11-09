package aws

import "sort"

// Tags are the effortless tags every resource carries, so status and
// cleanup can find what a deploy made.
type Tags map[string]string

// MakeTags are the standard tags for a handler's resources.
func MakeTags(project, stage, handler string) Tags {
	return Tags{
		"effortless:project": project,
		"effortless:stage":   stage,
		"effortless:handler": handler,
	}
}

// keys lists the tag keys in a stable order, so tag lists are deterministic.
func (t Tags) keys() []string {
	keys := make([]string, 0, len(t))
	for k := range t {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// StdName is the deterministic resource name: {project}-{stage}-{handler}.
func StdName(project, stage, handler string) string {
	return project + "-" + stage + "-" + handler
}
