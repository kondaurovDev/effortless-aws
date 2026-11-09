package cli

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/kondaurovDev/effortless-aws/internal/aws"
	"github.com/kondaurovDev/effortless-aws/internal/deploy"
	"github.com/kondaurovDev/effortless-aws/internal/discover"
)

// The `config` command manages the secrets handlers declare with
// defineSecret(): SSM SecureString parameters under /<project>/<stage>/.

type secretStatus struct {
	deploy.RequiredSecret
	set bool
}

// requiredSecrets lists the handlers' secrets with whether SSM has them.
func requiredSecrets(ctx context.Context, clients *aws.Clients, p *projectContext) ([]secretStatus, error) {
	patterns, err := p.needPatterns()
	if err != nil {
		return nil, err
	}
	files, err := discover.ExpandPatterns(p.dir, patterns)
	if err != nil {
		return nil, fail("%v", err)
	}
	d, err := discover.Discover(files)
	if err != nil {
		return nil, fail("%v", err)
	}
	required := deploy.CollectRequiredSecrets(d, p.project, p.stage)
	if len(required) == 0 {
		return nil, nil
	}
	names := make([]string, 0, len(required))
	for _, r := range required {
		names = append(names, r.SSMPath)
	}
	existing, err := clients.ExistingParameters(ctx, names)
	if err != nil {
		return nil, fail("ssm: %v", err)
	}
	out := make([]secretStatus, 0, len(required))
	for _, r := range required {
		out = append(out, secretStatus{RequiredSecret: r, set: existing[r.SSMPath]})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].HandlerName != out[j].HandlerName {
			return out[i].HandlerName < out[j].HandlerName
		}
		return out[i].SSMKey < out[j].SSMKey
	})
	return out, nil
}

// readSecret prompts for a value, hidden when stdin is a terminal.
func readSecret(prompt string) (string, error) {
	fmt.Fprint(os.Stderr, prompt+": ")
	if term.IsTerminal(int(os.Stdin.Fd())) {
		value, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		return strings.TrimSpace(string(value)), err
	}
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	return strings.TrimSpace(line), nil
}

func setSecret(ctx context.Context, clients *aws.Clients, p *projectContext, s deploy.RequiredSecret, value string) error {
	if err := clients.PutSecureParameter(ctx, s.SSMPath, value, ""); err != nil {
		return fail("ssm %s: %v", s.SSMPath, err)
	}
	if err := clients.TagParameter(ctx, s.SSMPath, aws.MakeTags(p.project, p.stage, s.HandlerName)); err != nil {
		return fail("ssm tags %s: %v", s.SSMPath, err)
	}
	return nil
}

func configCmd() *cobra.Command {
	var flags projectFlags
	root := &cobra.Command{
		Use:   "config",
		Short: "Set the secrets handlers declare with defineSecret()",
		Long:  "Without a subcommand, prompts for every missing secret of the stage and stores it as an SSM SecureString. `config list` shows which are set; `config set <key>` sets one.",
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := resolveProject(&flags)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			clients, err := aws.New(ctx, p.region)
			if err != nil {
				return fail("%v", err)
			}
			secrets, err := requiredSecrets(ctx, clients, p)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if len(secrets) == 0 {
				fmt.Fprintln(out, "No config parameters declared in handlers.")
				return nil
			}
			var missing []secretStatus
			for _, s := range secrets {
				if !s.set {
					missing = append(missing, s)
				}
			}
			if len(missing) == 0 {
				fmt.Fprintf(out, "\n  %s Nothing to do.\n\n", green("All parameters are set."))
				return nil
			}
			fmt.Fprintf(out, "\n%s %s\n\n", bold("Missing parameters"), dim("("+p.project+" / "+p.stage+")"))
			created := 0
			for _, s := range missing {
				value, err := readSecret(fmt.Sprintf("%s %s", s.SSMPath, dim("("+s.HandlerName+")")))
				if err != nil {
					return err
				}
				if value == "" {
					fmt.Fprintf(out, "  %s\n", dim("skipped"))
					continue
				}
				if err := setSecret(ctx, clients, p, s.RequiredSecret, value); err != nil {
					return err
				}
				fmt.Fprintf(out, "  %s created\n", green("✓"))
				created++
			}
			if created > 0 {
				fmt.Fprintf(out, "\n  %s %s\n\n", green(fmt.Sprintf("Created %d parameter(s)", created)), dim("(SecureString)"))
			} else {
				fmt.Fprint(out, "\n  No parameters created.\n\n")
			}
			return nil
		},
	}
	flags.register(root)

	list := &cobra.Command{
		Use:   "list",
		Short: "List the declared secrets and whether each is set",
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := resolveProject(&flags)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			clients, err := aws.New(ctx, p.region)
			if err != nil {
				return fail("%v", err)
			}
			secrets, err := requiredSecrets(ctx, clients, p)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if len(secrets) == 0 {
				fmt.Fprintln(out, "No config parameters declared in handlers.")
				return nil
			}
			fmt.Fprintf(out, "\n%s %s\n\n", bold("Config parameters"), dim("("+p.project+" / "+p.stage+")"))
			missing := 0
			for _, s := range secrets {
				icon, label := green("✓"), dim("set")
				if !s.set {
					icon, label = red("✗"), red("missing")
					missing++
				}
				fmt.Fprintf(out, "  %s %s  %s  %s\n", icon, dim(s.HandlerName), s.SSMPath, label)
			}
			if missing > 0 {
				fmt.Fprintf(out, "\n  %s — run %s to set them\n\n", yellow(fmt.Sprintf("%d missing", missing)), cyan("eff config"))
			} else {
				fmt.Fprintf(out, "\n  %s\n\n", green("All parameters are set."))
			}
			return nil
		},
	}
	flags.register(list)

	set := &cobra.Command{
		Use:   "set <key>",
		Short: "Set one secret by its SSM key",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := resolveProject(&flags)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			clients, err := aws.New(ctx, p.region)
			if err != nil {
				return fail("%v", err)
			}
			secrets, err := requiredSecrets(ctx, clients, p)
			if err != nil {
				return err
			}
			var match *secretStatus
			var keys []string
			for i := range secrets {
				if secrets[i].SSMKey == args[0] {
					match = &secrets[i]
				}
				keys = append(keys, secrets[i].SSMKey)
			}
			if match == nil {
				sort.Strings(keys)
				return fail("%q is not declared in any handler\n\nAvailable keys:\n  - %s", args[0], strings.Join(keys, "\n  - "))
			}
			value, err := readSecret("Value for " + cyan(args[0]))
			if err != nil {
				return err
			}
			if err := setSecret(ctx, clients, p, match.RequiredSecret, value); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "\n  %s %s %s\n", green("✓"), cyan(match.SSMPath), dim("(SecureString)"))
			return nil
		},
	}
	flags.register(set)
	root.AddCommand(list, set)
	return root
}
