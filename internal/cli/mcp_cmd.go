// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/paps-jp/pinion/internal/client"
	"github.com/paps-jp/pinion/internal/mcp"
	"github.com/paps-jp/pinion/internal/version"
)

const mcpUsage = `mcp ALIAS [--allow-write [--no-approval]] [--session ID] | mcp approvals ALIAS [--status pending] | mcp approve|reject ALIAS ID... | mcp token ALIAS [--policy JSON-FILE] [--expiry 8h] [--allow-write]`

// runMCP serves the Model Context Protocol over stdio for one alias, or
// manages the approvals of agent writes.
func runMCP(a *App, args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "approvals":
			return runMCPApprovals(a, args[1:])
		case "approve", "reject":
			return runMCPDecide(a, args[0] == "approve", args[1:])
		case "token":
			return runMCPToken(a, args[1:])
		}
	}
	fl := newFlags()
	allowWrite := fl.Bool("allow-write")
	noApproval := fl.Bool("no-approval")
	session := fl.String("session", "")
	pos, err := fl.Parse(args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("expected `pinion %s` (configure it as a stdio MCP server in your AI client)", mcpUsage)
	}
	t, err := a.parseTarget(pos[0], true)
	if err != nil {
		return err
	}
	if t.Bucket != "" {
		return usagef("expected ALIAS, got %q", pos[0])
	}
	if *noApproval && !*allowWrite {
		return usagef("--no-approval only makes sense with --allow-write")
	}
	if *session == "" {
		*session = a.Getenv("PINION_AGENT_SESSION")
	}
	tools := append(mcp.ReadTools(t.c), a.doctorTool(t))
	mode := "Read-only: no tool can change data."
	switch {
	case *allowWrite && *noApproval:
		dev, err := t.c.IsDev(a.Ctx)
		if err != nil {
			return fmt.Errorf("check the server for --no-approval: %w", err)
		}
		if !dev {
			return usagef("--no-approval is only allowed against development servers (pinion server --dev or pinion dev); approve writes with `pinion mcp approve` instead")
		}
		tools = append(tools, mcp.DirectTools(t.c)...)
		mode = "Writes run immediately (development server, approvals off)."
	case *allowWrite:
		tools = append(tools, mcp.GatedTools(t.c, *session)...)
		mode = "Write tools only record a plan: a person must approve each one before it runs; then check approval_status."
	}
	s := &mcp.Server{Name: "pinion", Version: version.Version, Tools: tools,
		Instructions: "Tools for the Pinion S3 object storage at " + t.c.Endpoint.String() + ". " + mode +
			" Use search_objects to find objects by tags, metadata, size or age."}
	return s.Serve(a.Ctx, a.Stdin, a.Stdout)
}

func (a *App) doctorTool(t target) mcp.Tool {
	return mcp.Tool{Name: "doctor", Title: "Diagnose", Description: "Run connectivity, clock, TLS, auth and protection checks with hints.", ReadOnly: true,
		InputSchema: mcp.Object(map[string]any{}),
		Call: func(ctx context.Context, raw json.RawMessage) (string, any, error) {
			var checks []check
			a.remoteChecks(t.Alias, func(c check) { checks = append(checks, c) })
			var b strings.Builder
			for _, ch := range checks {
				fmt.Fprintf(&b, "[%s] %s: %s", ch.Status, ch.Name, ch.Message)
				if ch.Hint != "" && ch.Status != "ok" {
					fmt.Fprintf(&b, " (hint: %s)", ch.Hint)
				}
				b.WriteByte('\n')
			}
			return b.String(), map[string]any{"checks": checks}, nil
		}}
}

func (a *App) aliasClient(arg string) (*client.Client, error) {
	t, err := a.parseTarget(arg, true)
	if err != nil {
		return nil, err
	}
	if t.Bucket != "" {
		return nil, usagef("expected ALIAS, got %q", arg)
	}
	return t.c, nil
}

func runMCPApprovals(a *App, args []string) error {
	fl := newFlags()
	status := fl.String("status", "")
	pos, err := fl.Parse(args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("expected `pinion mcp approvals ALIAS [--status pending]`")
	}
	c, err := a.aliasClient(pos[0])
	if err != nil {
		return err
	}
	list, err := c.Approvals(a.Ctx, *status)
	if err != nil {
		return err
	}
	if a.JSON {
		for _, ap := range list {
			a.printJSON(a.Stdout, ap)
		}
		return nil
	}
	if len(list) == 0 {
		fmt.Fprintln(a.Stdout, "No approval requests.")
		return nil
	}
	tw := tabwriter.NewWriter(a.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tSTATUS\tREQUESTER\tCREATED\tSUMMARY")
	for _, ap := range list {
		who := ap.RequesterName
		if who == "" {
			who = ap.Requester
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", ap.ID, ap.Status, who, ap.Created.Local().Format(time.DateTime), ap.Summary)
	}
	return tw.Flush()
}

func runMCPDecide(a *App, approve bool, args []string) error {
	verb := map[bool]string{true: "approve", false: "reject"}[approve]
	pos, err := newFlags().Parse(args)
	if err != nil {
		return err
	}
	if len(pos) < 2 {
		return usagef("expected `pinion mcp %s ALIAS ID...`", verb)
	}
	c, err := a.aliasClient(pos[0])
	if err != nil {
		return err
	}
	failed := 0
	for _, id := range pos[1:] {
		ap, err := c.DecideApproval(a.Ctx, id, approve)
		if err != nil {
			a.reportError(err)
			failed++
			continue
		}
		text := fmt.Sprintf("%s: %s — %s", ap.ID, ap.Status, ap.Summary)
		switch ap.Status {
		case "done":
			text += "\n  " + ap.Result
		case "failed":
			text += "\n  error: " + ap.Error
			failed++
		}
		a.emit(ap, text)
	}
	if failed > 0 {
		return fmt.Errorf("%d request(s) could not be %sd or failed", failed, verb)
	}
	return nil
}

func runSearch(a *App, args []string) error {
	fl := newFlags()
	limit := fl.String("limit", "100")
	all := fl.Bool("all")
	sortBy := fl.String("sort", "")
	perObject := fl.String("per-object", "0")
	perGroup := fl.String("per-group", "0")
	allDocs := fl.Bool("all-documents")
	pos, err := fl.Parse(args)
	if err != nil {
		return err
	}
	if len(pos) < 1 {
		return usagef("expected `pinion %s`", searchUsage)
	}
	switch *sortBy {
	case "", "relevance", "key":
	default:
		return usagef("--sort must be relevance or key")
	}
	t, err := a.parseTarget(pos[0], true)
	if err != nil {
		return err
	}
	if t.Key != "" {
		return usagef("search takes ALIAS or ALIAS/BUCKET; put key conditions in the query (key^prefix/)")
	}
	n := 0
	if _, err := fmt.Sscan(*limit, &n); err != nil || n < 1 || n > 10000 {
		return usagef("--limit must be 1-10000")
	}
	so := client.SearchOptions{Sort: *sortBy, AllDocuments: *allDocs}
	if _, err := fmt.Sscan(*perObject, &so.PerObject); err != nil || so.PerObject < 0 || so.PerObject > 1000 {
		return usagef("--per-object must be 1-1000")
	}
	if _, err := fmt.Sscan(*perGroup, &so.PerGroup); err != nil || so.PerGroup < 0 || so.PerGroup > 100000 {
		return usagef("--per-group must be 1-100000")
	}
	query := strings.Join(pos[1:], " ")
	after, found, scanned := "", 0, 0
	warned := false
	for {
		res, err := t.c.SearchWith(a.Ctx, t.Bucket, query, n-found, after, so)
		if err != nil {
			return err
		}
		if len(res.Indexing) > 0 && !warned && !a.JSON {
			warned = true
			fmt.Fprintf(a.Stderr, "Still indexing the contents of %s: text: results may be incomplete (pinion search-text status).\n", strings.Join(res.Indexing, ", "))
		}
		scanned += res.Scanned
		for _, o := range res.Objects {
			found++
			if a.JSON {
				a.printJSON(a.Stdout, o)
				continue
			}
			in := ""
			if len(o.TextFields) > 0 {
				in = "  (" + strings.Join(o.TextFields, ", ") + ")"
			}
			fmt.Fprintf(a.Stdout, "%s  %8s  %s/%s%s\n", o.Modified.Local().Format(time.DateTime), humanSize(o.Size), o.Bucket, o.Key, in)
			printSnippets(a.Stdout, "    ", o.Snippets)
			for _, d := range o.Documents {
				var about []string
				if d.Group != "" {
					about = append(about, d.Group)
				}
				if !d.Time.IsZero() {
					about = append(about, d.Time.Local().Format(time.DateTime))
				}
				if len(d.Fields) > 0 {
					about = append(about, strings.Join(d.Fields, ", "))
				}
				fmt.Fprintf(a.Stdout, "    line %d  %s  (%s)\n", d.Line, d.Key, strings.Join(about, "; "))
				printSnippets(a.Stdout, "        ", d.Snippets)
			}
			if more := o.DocumentsMatched - len(o.Documents); more > 0 {
				fmt.Fprintf(a.Stdout, "    ... %d more document(s) (--per-object)\n", more)
			}
		}
		if !res.Truncated || res.Next == "" || (!*all && found >= n) {
			if !a.JSON {
				more := ""
				if res.Truncated {
					more = " (more results: raise --limit or pass --all)"
				}
				fmt.Fprintf(a.Stderr, "%d match(es), %d object(s) scanned%s\n", found, scanned, more)
			}
			return nil
		}
		if *all {
			n = found + 1000
		}
		after = res.Next
	}
}

const searchUsage = `search ALIAS[/BUCKET] QUERY... [--limit 100] [--all] [--sort relevance|key] [--per-object 10] [--per-group N] [--all-documents]`

// printSnippets prints snippets, the text term in brackets.
func printSnippets(w io.Writer, indent string, sns []client.SearchSnippet) {
	for _, sn := range sns {
		var b strings.Builder
		for _, p := range sn.Parts {
			if p.Hit {
				b.WriteString("[" + p.Text + "]")
			} else {
				b.WriteString(p.Text)
			}
		}
		fmt.Fprintf(w, "%s%s: %s\n", indent, sn.Field, b.String())
	}
}

// runMCPToken creates temporary credentials for an AI client that speaks
// MCP over HTTP (POST /pinion/mcp with Authorization: Bearer ...).
func runMCPToken(a *App, args []string) error {
	fl := newFlags()
	policyFile := fl.String("policy", "")
	expiry := fl.String("expiry", "8h")
	write := fl.Bool("allow-write")
	pos, err := fl.Parse(args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("expected `pinion mcp token ALIAS [--policy JSON-FILE] [--expiry 8h] [--allow-write]`")
	}
	c, err := a.aliasClient(pos[0])
	if err != nil {
		return err
	}
	d, err := time.ParseDuration(*expiry)
	if err != nil || d < 15*time.Minute || d > 12*time.Hour {
		return usagef("--expiry must be between 15m and 12h")
	}
	var policy []byte
	if *policyFile != "" {
		if policy, err = os.ReadFile(*policyFile); err != nil {
			return err
		}
	}
	creds, err := c.AssumeRole(a.Ctx, d, policy, "mcp")
	if err != nil {
		return err
	}
	u := *c.Endpoint
	u.Path = mcp.Path
	if *write {
		u.RawQuery = "write=1"
	}
	token := mcp.EncodeBearer(creds.AccessKeyID, creds.SecretAccessKey, creds.SessionToken)
	out := map[string]any{"url": u.String(), "token": token, "expires": creds.Expiration}
	a.emit(out, fmt.Sprintf("MCP endpoint : %s\nBearer token : %s\nExpires      : %s\n\nAdd it to your AI client as a Streamable HTTP MCP server with the header\n  Authorization: Bearer <token>\nThe token carries this key's rights (narrowed by --policy) until it expires.",
		u.String(), token, creds.Expiration.Local().Format(time.DateTime)))
	return nil
}
