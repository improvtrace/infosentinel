// infosentinel: an interest-based information collection agent built on CloudWeGo Eino.
//
// Config: config.yaml holds only the bootstrap settings (database/log); business config is
// stored in SQLite and maintained through the web admin UI. The HTTP transport is
// kratos transport/http, and dependency injection uses google/wire (see wire.go /
// provider.go and the ProviderSet of each package).
//
// Usage:
//
//	infosentinel run                 run all subscriptions
//	infosentinel run -topic name     run only the subscriptions of the given topic
//	infosentinel serve               run continuously, executing each subscription on its cron schedule (includes the web admin UI)
//	infosentinel list                print an overview of topics/targets/subscriptions
//	infosentinel migrate             initialize/upgrade the database (built-in default config included), then exit
//	infosentinel probe               read-only probe of model service and search service connectivity
//	infosentinel plan [name]         generate and print a subscription's index plan without collecting anything
//	infosentinel -c other.yaml run   specify the bootstrap config file
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	klog "github.com/go-kratos/kratos/v2/log"

	"github.com/tomasgdl/infosentinel/backend/internal/agent"
	"github.com/tomasgdl/infosentinel/backend/internal/artifact"
	"github.com/tomasgdl/infosentinel/backend/internal/config"
	"github.com/tomasgdl/infosentinel/backend/internal/repository"
	"github.com/tomasgdl/infosentinel/backend/internal/repository/data"
	"github.com/tomasgdl/infosentinel/backend/internal/runner"
)

// version is injected at build time (-ldflags "-X main.version=..." in make build) and defaults to dev.
var version = "dev"

const usage = `infosentinel — an interest-based information collection agent built on Eino

Usage:
  infosentinel [flags] <run|serve|list|migrate|probe|plan>

Subcommands:
  run     run subscriptions (all by default; only one with -topic): collect → summarize → push
  serve   run continuously, executing each subscription on its cron schedule; built-in web admin UI (kratos HTTP)
  list    print an overview of the topics / push targets / subscriptions in the config
  migrate initialize or upgrade the database schema; the built-in default config is written by the migration (idempotent), then exit
  probe   read-only probe of model service and search service connectivity and latency; no subscription is run, exit code is 1 if any of them is unreachable
  plan    generate and print a subscription's index plan (the result of intent recognition) without collecting anything; the subscription name may be omitted when only one subscription is configured

Flags:
  -c string     path of the bootstrap config file (default "config.yaml"; holds only database / log / storage)
  -topic string  run subcommand: run only the subscriptions of the given topic
  -json         plan subcommand: output the index plan as JSON
  -version      print version information
`

// cliApp bundles the dependencies required by the CLI subcommands (run/list/migrate/probe/plan); injected by initCLI.
type cliApp struct {
	Boot    *config.Bootstrap
	Data    *data.Data
	Log     *klog.Helper
	Secrets *config.Resolver
}

func main() {
	var (
		cfgPath     string
		topicName   string
		planAsJSON  bool
		showVersion bool
	)
	flag.StringVar(&cfgPath, "c", "config.yaml", "path of the bootstrap config file")
	flag.StringVar(&topicName, "topic", "", "run subcommand: run only the subscriptions of the given topic")
	flag.BoolVar(&planAsJSON, "json", false, "plan subcommand: output the index plan as JSON")
	flag.BoolVar(&showVersion, "version", false, "print version information")
	flag.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	flag.Parse()

	if showVersion {
		fmt.Printf("infosentinel %s\n", version)
		return
	}

	cmd := flag.Arg(0)
	if cmd == "" {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}

	switch cmd {
	case "serve":
		serveMain(cfgPath)
	case "run", "list", "migrate", "probe", "plan":
		cliMain(cmd, cfgPath, topicName, flag.Arg(1), planAsJSON)
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand: %q\n\n%s", cmd, usage)
		os.Exit(2)
	}
}

// serveMain is the long-running mode: wire builds the kratos app and runs it (signal handling is left to kratos).
func serveMain(cfgPath string) {
	app, cleanup, err := initApp(cfgPath)
	if err != nil {
		log.Fatalf("init app failed: %v", err)
	}
	defer cleanup()
	if err := app.Run(); err != nil {
		log.Fatalf("app exited unexpectedly: %v", err)
	}
}

// cliMain handles the CLI subcommands: wire builds the dependencies, then the command is dispatched.
func cliMain(cmd, cfgPath, topicName, subName string, planAsJSON bool) {
	cli, cleanup, err := initCLI(cfgPath)
	if err != nil {
		log.Fatalf("init failed: %v", err)
	}
	defer cleanup()

	// migrate: only initialize/upgrade the database (the migration writes the built-in default config), then exit
	if cmd == "migrate" {
		res := cli.Data.MigrationResult()
		printMigration(res, cli.Boot.Database.Path)
		cli.Log.Infow("database migrated",
			"db", cli.Boot.Database.Path,
			"from", res.From,
			"to", res.To,
			"applied", len(res.Applied),
		)
		return
	}

	cfg := loadEffective(cli.Log, cli.Data)
	// The output of -json must be directly parseable by other programs: in that case the startup log is not written to standard output
	if cmd != "plan" || !planAsJSON {
		cli.Log.Infow("cli started",
			"command", cmd,
			"version", version,
			"db", cli.Boot.Database.Path,
			"log", cli.Boot.Log.Path,
			"subscriptions", len(cfg.Subscriptions),
			"schema", cli.Data.MigrationResult().To,
		)
	}

	switch cmd {
	case "run":
		run(cfg, cli.Boot, cli.Secrets, cli.Log, topicName)
	case "list":
		list(cfg)
	case "probe":
		probe(cfg, cli.Boot, cli.Secrets, cli.Log)
	case "plan":
		planIndex(cfg, cli.Secrets, cli.Log, subName, planAsJSON)
	}
}

// printMigration prints the result of the migrate subcommand.
func printMigration(res data.MigrationResult, dbPath string) {
	if len(res.Applied) == 0 {
		fmt.Printf("database already up to date at version %s: %s\n", res.To, dbPath)
		return
	}
	if res.From == "" {
		fmt.Printf("database initialized → %s: %s\n", res.To, dbPath)
	} else {
		fmt.Printf("database upgraded %s → %s: %s\n", res.From, res.To, dbPath)
	}
	for _, version := range res.Applied {
		fmt.Printf("  applied %s\n", version)
	}
}

// loadEffective loads the effective config from the database.
func loadEffective(lg *klog.Helper, repo repository.Repository) *repository.Config {
	cfg, err := repo.LoadConfig(context.Background())
	if err != nil {
		lg.Fatalf("load database config failed: %v", err)
	}
	return cfg
}

// selectSubscriptions selects the subscriptions to run by the -topic argument (a subscription name); empty = all.
func selectSubscriptions(cfg *repository.Config, name string) ([]repository.Subscription, error) {
	if name == "" {
		return cfg.Subscriptions, nil
	}
	s := cfg.SubscriptionByName(name)
	if s == nil {
		return nil, fmt.Errorf("subscription %q not found (use the list subcommand to view the available subscriptions)", name)
	}
	return []repository.Subscription{*s}, nil
}

// run executes the selected subscriptions; one subscription failing does not affect the others, and the exit code is summarized at the end.
func run(cfg *repository.Config, boot *config.Bootstrap, secrets *config.Resolver, lg *klog.Helper, name string) {
	subs, err := selectSubscriptions(cfg, name)
	if err != nil {
		lg.Fatalf("select subscription failed: %v", err)
	}

	// Artifact space collection: in-app message delivery writes to it; a missing password is not fatal (local drivers / private key login need none)
	ctx := context.Background()
	spaces := artifact.NewSpaces()
	for i := range cfg.Storage.Spaces {
		space := &cfg.Storage.Spaces[i]
		password, perr := secrets.StoragePassword(ctx, space.Name, "")
		if perr != nil {
			lg.Warnw("storage space password resolve failed, accessing without password", "space", space.Name, "error", perr)
		}
		mgr, err := artifact.Build(space, boot.Storage.BaseDir, password)
		if err != nil {
			lg.Fatalf("init storage space %q failed: %v", space.Name, err)
		}
		spaces.Add(space, mgr)
	}

	r := runner.New(cfg, secrets, spaces, boot.StateDir, lg)
	var failed []string
	for _, s := range subs {
		// Task duration is capped by agent steps × the per-request model timeout; no extra timeout is imposed on the whole run.
		// A CLI run leaves no run record, so its mails get a Message-ID that no reply can be matched to.
		if _, _, err := r.RunTask(context.Background(), s, ""); err != nil {
			lg.Warnw("subscription run failed", "subscription", s.Name, "error", err)
			failed = append(failed, s.Name)
		}
	}
	if len(failed) > 0 {
		lg.Fatalf("run finished with failures, %d/%d subscriptions failed (%s)", len(failed), len(subs), strings.Join(failed, ", "))
	}
	lg.Infow("run finished", "subscriptions", len(subs))
}

// list prints an overview of the config.
func list(cfg *repository.Config) {
	fmt.Println("Topics:")
	for _, t := range cfg.Topics {
		fmt.Printf("  %-20s prompt %d chars\n", t.Name, len([]rune(t.Prompt)))
	}
	fmt.Println("Push targets:")
	for _, t := range cfg.Targets {
		fmt.Printf("  %-20s %-6s → %s\n", t.Name, t.Type, t.To)
	}
	fmt.Println("Artifact spaces:")
	for _, sp := range cfg.Storage.Spaces {
		fmt.Printf("  %-20s %-6s path=%q period=%dd\n", sp.Name, sp.Type, sp.Path, sp.PeriodDays)
	}
	fmt.Println("Subscriptions:")
	for _, s := range cfg.Subscriptions {
		fmt.Printf("  name=%-20s topics=%v cron=%-14s targets=%v space=%s\n", s.Name, s.Topics, s.Cron, s.Targets, s.Space)
	}
}

// probe performs a read-only check of the environment: it tests connectivity to the model
// service and each search provider and prints the elapsed time, without running any
// subscription. It exits with a non-zero status when a configured service is unreachable.
func probe(cfg *repository.Config, boot *config.Bootstrap, secrets *config.Resolver, lg *klog.Helper) {
	// The probe reads and writes neither artifact spaces nor dedup state: pass an empty artifact space collection
	r := runner.New(cfg, secrets, artifact.NewSpaces(), boot.StateDir, lg)
	report := r.Preflight(context.Background())
	fmt.Print(formatProbe(report))
	if n := len(failedChecks(report)); n > 0 {
		lg.Fatalf("probe finished with failures, %d check(s) failed", n)
	}
}

// failedChecks returns the checks of the report that did not pass (those skipped because they are not configured do not count).
func failedChecks(report *runner.PreflightReport) []runner.Check {
	var failed []runner.Check
	for _, c := range report.Checks {
		if !c.OK && !c.Skipped {
			failed = append(failed, c)
		}
	}
	return failed
}

// formatProbe renders the probe report: one row per check with four columns in order:
// result, name, elapsed time, note.
// Passed checks have no note to add; the error text of failed checks is long, so it is
// listed separately at the end.
func formatProbe(report *runner.PreflightReport) string {
	statuses := make([]string, len(report.Checks))
	nameWidth, durationWidth := 0, 0
	for i, c := range report.Checks {
		statuses[i] = "failed"
		if c.OK {
			statuses[i] = "passed"
		} else if c.Skipped {
			statuses[i] = "skipped"
		}
		nameWidth = max(nameWidth, displayWidth(c.Name))
		durationWidth = max(durationWidth, displayWidth(c.Duration))
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Preflight %s (read-only checks, no subscription is run)\n", report.At.Local().Format(time.DateTime))
	for i, c := range report.Checks {
		note := ""
		if c.Skipped {
			note = c.Message
		}
		fmt.Fprintf(&b, "  %s  %s  %s  %s\n",
			pad(statuses[i], displayWidth("skipped")),
			pad(c.Name, nameWidth),
			pad(c.Duration, durationWidth),
			note,
		)
	}
	if failed := failedChecks(report); len(failed) > 0 {
		fmt.Fprintf(&b, "\nFailed checks (%d):\n", len(failed))
		for _, c := range failed {
			fmt.Fprintf(&b, "  %s: %s\n", c.Name, c.Message)
		}
	}
	return b.String()
}

// pad pads the string on the right with spaces up to the given display width.
func pad(s string, width int) string {
	return s + strings.Repeat(" ", max(0, width-displayWidth(s)))
}

// displayWidth returns the display width of a string in a terminal: CJK and fullwidth
// characters count as 2 columns, everything else as 1.
// fmt's width counts code points, so using it directly to align names that mix Chinese and
// English yields misaligned columns.
func displayWidth(s string) int {
	w := 0
	for _, r := range s {
		if r >= 0x2E80 {
			w += 2
		} else {
			w++
		}
	}
	return w
}

// planIndex generates and prints a subscription's index plan. It makes a single model call
// and collects nothing: this is the entry point for reviewing the result of intent
// recognition, and the plan only goes on to execution once it looks right.
func planIndex(cfg *repository.Config, secrets *config.Resolver, lg *klog.Helper, name string, asJSON bool) {
	sub := selectSubscription(cfg, name)
	apiKey, err := secrets.LLMAPIKey(context.Background())
	if err != nil {
		lg.Fatalf("resolve llm api key failed: %v", err)
	}
	topics := make([]repository.Topic, 0, len(sub.Topics))
	for _, t := range sub.Topics {
		if topic := cfg.TopicByName(t); topic != nil {
			topics = append(topics, *topic)
		}
	}

	plan, err := agent.Plan(context.Background(), cfg, apiKey, agent.PlanInput{
		Topics:    topics,
		Synthesis: sub.Synthesis,
	})
	if err != nil {
		lg.Fatalf("plan index failed: %v", err)
	}
	if asJSON {
		raw, err := json.MarshalIndent(plan, "", "  ")
		if err != nil {
			lg.Fatalf("encode plan failed: %v", err)
		}
		fmt.Println(string(raw))
		return
	}
	fmt.Print(formatPlan(*sub, topics, plan))
}

// selectSubscription selects the subscription by name; when no name is given and exactly one subscription is configured, that one is used.
func selectSubscription(cfg *repository.Config, name string) *repository.Subscription {
	if name == "" {
		if len(cfg.Subscriptions) == 1 {
			return &cfg.Subscriptions[0]
		}
		names := make([]string, 0, len(cfg.Subscriptions))
		for _, s := range cfg.Subscriptions {
			names = append(names, s.Name)
		}
		log.Fatalf("specify the subscription name: infosentinel plan <subscription> (existing subscriptions: %s)", strings.Join(names, ", "))
	}
	if s := cfg.SubscriptionByName(name); s != nil {
		return s
	}
	log.Fatalf("subscription %q not found (use the list subcommand to view the available subscriptions)", name)
	return nil
}

// formatPlan renders the index plan as text that is easy to review: grouped by topic, one block per need.
func formatPlan(sub repository.Subscription, topics []repository.Topic, plan *agent.IndexPlan) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Subscription: %s (%d topics, %d needs, %d queries)\n", sub.Name, len(sub.Topics), len(plan.Needs), countQueries(plan))

	current := ""
	for _, n := range plan.Needs {
		if n.Topic != current {
			current = n.Topic
			fmt.Fprintf(&b, "\nTopic %s", current)
			if sections := agent.ReportSections(topicByName(topics, current)); len(sections) > 0 {
				fmt.Fprintf(&b, " (sections: %s)", strings.Join(sections, ", "))
			}
			b.WriteString("\n")
		}

		fmt.Fprintf(&b, "  [%s] %s\n", n.ID, n.Intent)
		fmt.Fprintf(&b, "       Where: %s | %s | %s | within %d hours | method %s\n",
			strings.Join(n.Where.Kinds, ", "), strings.Join(n.Where.Languages, ", "), regionOr(n.Where.Region),
			n.Where.FreshnessHours, n.Method)
		for i, q := range n.Queries {
			prefix := "                "
			if i == 0 {
				prefix = "       Queries: "
			}
			fmt.Fprintf(&b, "%s%s\n", prefix, q.String())
		}
		fmt.Fprintf(&b, "       Sections: %s | min %d items | weights: authority %d, recency %d, relevance %d\n",
			strings.Join(n.Sections, ", "), n.MinItems, n.Weight.Authority, n.Weight.Recency, n.Weight.Relevance)
	}
	return b.String()
}

// countQueries returns the total number of queries in the plan.
func countQueries(plan *agent.IndexPlan) int {
	total := 0
	for _, n := range plan.Needs {
		total += len(n.Queries)
	}
	return total
}

// topicByName looks up a topic by name; it returns an empty topic when none matches (no report sections can be parsed in that case).
func topicByName(topics []repository.Topic, name string) repository.Topic {
	for _, t := range topics {
		if t.Name == name {
			return t
		}
	}
	return repository.Topic{}
}

// regionOr returns the region, or states that it is unrestricted when there is none.
func regionOr(region string) string {
	if region == "" {
		return "any region"
	}
	return region
}
