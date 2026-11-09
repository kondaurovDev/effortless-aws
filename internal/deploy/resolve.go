package deploy

import (
	"fmt"
	"sort"
	"strings"

	"github.com/kondaurovDev/effortless-aws/internal/discover"
)

// Permissions a handler gets for each kind of dep it declares.
var (
	tableClientPermissions  = []string{"dynamodb:GetItem", "dynamodb:PutItem", "dynamodb:DeleteItem", "dynamodb:Query", "dynamodb:Scan", "dynamodb:UpdateItem", "dynamodb:BatchGetItem", "dynamodb:BatchWriteItem"}
	bucketClientPermissions = []string{"s3:GetObject", "s3:PutObject", "s3:DeleteObject", "s3:ListBucket"}
	sesPermissions          = []string{"ses:SendEmail", "ses:SendRawEmail"}
	queueClientPermissions  = []string{"sqs:SendMessage", "sqs:SendMessageBatch", "sqs:GetQueueUrl"}
	workerClientPermissions = []string{"sqs:SendMessage", "sqs:GetQueueUrl", "ecs:DescribeServices", "ecs:UpdateService"}
	ssmPermissions          = []string{"ssm:GetParameter", "ssm:GetParameters"}
)

// resources maps dep names to what they point at: the resource names the
// runtime clients need, derived deterministically from project and stage.
type resources struct {
	tables  map[string]string // export → table name
	buckets map[string]string // export → bucket name
	mailers map[string]string // export → domain
	queues  map[string]string // export → queue name
	workers map[string]string // export → "name:idleTimeoutSec"
}

func buildResources(d *discover.Discovered, project, stage string) (*resources, error) {
	r := &resources{tables: map[string]string{}, buckets: map[string]string{}, mailers: map[string]string{}, queues: map[string]string{}, workers: map[string]string{}}
	for _, h := range d.Flatten() {
		name := project + "-" + stage + "-" + h.ExportName
		switch h.Type {
		case discover.Table:
			r.tables[h.ExportName] = name
		case discover.Bucket:
			r.buckets[h.ExportName] = strings.ToLower(name)
		case discover.Mailer:
			r.mailers[h.ExportName] = Config(h.Config.Config).String("domain")
		case discover.Queue:
			r.queues[h.ExportName] = name
		case discover.Worker:
			idle, err := Config(h.Config.Config).Seconds("idleTimeout", 300)
			if err != nil {
				return nil, fmt.Errorf("%s: idleTimeout: %w", h.ExportName, err)
			}
			r.workers[h.ExportName] = fmt.Sprintf("%s:%d", name, idle)
		}
	}
	return r, nil
}

func (r *resources) has(key string) bool {
	_, t := r.tables[key]
	_, b := r.buckets[key]
	_, m := r.mailers[key]
	_, q := r.queues[key]
	_, w := r.workers[key]
	return t || b || m || q || w
}

// validateHandlerNames rejects default exports and duplicate names.
func validateHandlerNames(d *discover.Discovered) []string {
	var errs []string
	seen := map[string][]string{}
	var order []string
	for _, h := range d.Flatten() {
		if h.ExportName == "default" {
			errs = append(errs, fmt.Sprintf("Default export in %s is not supported. Use a named export: export const myHandler = %s(...)", h.File, discover.Handlers[h.Type].DefineFn))
			continue
		}
		if _, ok := seen[h.ExportName]; !ok {
			order = append(order, h.ExportName)
		}
		seen[h.ExportName] = append(seen[h.ExportName], fmt.Sprintf("%s (%s)", h.File, h.Type))
	}
	for _, name := range order {
		if locations := seen[name]; len(locations) > 1 {
			errs = append(errs, fmt.Sprintf("Duplicate handler name %q: %s", name, strings.Join(locations, ", ")))
		}
	}
	return errs
}

// validateDeps checks every dep names a discovered table, bucket, mailer,
// queue or worker.
func validateDeps(d *discover.Discovered, r *resources) []string {
	var errs []string
	for _, h := range d.Flatten() {
		for _, key := range h.Config.DepsKeys {
			if !r.has(key) {
				errs = append(errs, fmt.Sprintf("Handler %q depends on %q, but no matching table, bucket, mailer, queue, or worker handler was found. Make sure it is exported.", h.ExportName, key))
			}
		}
	}
	return errs
}

// handlerEnv is what a handler's deps and secrets turn into.
type handlerEnv struct {
	Env         map[string]string
	Permissions []string
}

func (e *handlerEnv) add(perms ...string) {
	for _, p := range perms {
		found := false
		for _, existing := range e.Permissions {
			if existing == p {
				found = true
				break
			}
		}
		if !found {
			e.Permissions = append(e.Permissions, p)
		}
	}
}

// resolveEnv turns deps into EFF_DEP_* variables with the permissions each
// kind needs, and secrets into EFF_PARAM_* SSM paths with read permission.
func resolveEnv(depsKeys []string, secrets []discover.SecretEntry, r *resources, project, stage string) *handlerEnv {
	out := &handlerEnv{Env: map[string]string{}}
	var hasTable, hasBucket, hasMailer, hasQueue, hasWorker bool
	for _, key := range depsKeys {
		switch {
		case r.tables[key] != "":
			out.Env["EFF_DEP_"+key] = "table:" + r.tables[key]
			hasTable = true
		case r.buckets[key] != "":
			out.Env["EFF_DEP_"+key] = "bucket:" + r.buckets[key]
			hasBucket = true
		case r.mailers[key] != "":
			out.Env["EFF_DEP_"+key] = "mailer:" + r.mailers[key]
			hasMailer = true
		case r.queues[key] != "":
			out.Env["EFF_DEP_"+key] = "queue:" + r.queues[key]
			hasQueue = true
		case r.workers[key] != "":
			out.Env["EFF_DEP_"+key] = "worker:" + r.workers[key]
			hasWorker = true
		}
	}
	if hasTable {
		out.add(tableClientPermissions...)
	}
	if hasBucket {
		out.add(bucketClientPermissions...)
	}
	if hasMailer {
		out.add(sesPermissions...)
	}
	if hasQueue {
		out.add(queueClientPermissions...)
	}
	if hasWorker {
		out.add(workerClientPermissions...)
	}
	if len(secrets) > 0 {
		for _, s := range secrets {
			out.Env["EFF_PARAM_"+s.PropName] = ssmPath(project, stage, s.SSMKey)
		}
		out.add(ssmPermissions...)
	}
	return out
}

func ssmPath(project, stage, key string) string {
	return "/" + project + "/" + stage + "/" + key
}

// sortedKeys of a string map.
func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
