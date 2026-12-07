// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const backupUsage = `backup nearby ALIAS   (the Pinion servers on this network)
       pinion backup connect ALIAS ADDRESS [--buckets a,b] [--future] [--deletes]   (ask; the other server approves)
       pinion backup requests ALIAS | approve ALIAS ID | decline ALIAS ID
       pinion backup receive ALIAS   (show a receiving code: valid 15 minutes, once)
       pinion backup pair ALIAS CODE [--address URL] [--buckets a,b] [--future] [--deletes]
       pinion backup status ALIAS | stop ALIAS LINK | stop-receiving ALIAS LINK`

// runBackup sets up backups between Pinion servers: by a request that the
// receiving server approves after comparing a number, or with a receiving
// code that the receiving server shows and the sending server enters.
func runBackup(a *App, args []string) error {
	fl := newFlags()
	address := fl.String("address", "")
	buckets := fl.String("buckets", "")
	future := fl.Bool("future")
	deletes := fl.Bool("deletes")
	pos, err := fl.Parse(args)
	if err != nil {
		return err
	}
	if len(pos) < 2 {
		return usagef("expected `pinion %s`", backupUsage)
	}
	c, err := a.adminClient(pos[1])
	if err != nil {
		return err
	}
	switch {
	case pos[0] == "nearby" && len(pos) == 2:
		var v struct {
			Enabled bool `json:"enabled"`
			Servers []struct {
				Name      string `json:"name"`
				Version   string `json:"version"`
				URL       string `json:"url"`
				Console   string `json:"console"`
				Nodes     int    `json:"nodes"`
				Requests  bool   `json:"requests"`
				Linked    bool   `json:"linked"`
				Receiving bool   `json:"receiving"`
			} `json:"servers"`
		}
		if err := c.Admin(a.Ctx, http.MethodGet, "/backup/nearby", nil, nil, &v); err != nil {
			return err
		}
		if a.JSON {
			a.printJSON(a.Stdout, v)
			return nil
		}
		if !v.Enabled {
			fmt.Fprintln(a.Stdout, "This server does not look for others on the network (PINION_LAN_DISCOVERY=off).")
			return nil
		}
		if len(v.Servers) == 0 {
			fmt.Fprintln(a.Stdout, "No other Pinion server answered on this network. A server elsewhere can still be reached by its address: `pinion backup connect "+pos[1]+" ADDRESS`.")
			return nil
		}
		for _, s := range v.Servers {
			var notes []string
			if s.Nodes > 1 {
				notes = append(notes, fmt.Sprintf("%d servers", s.Nodes))
			}
			if s.Linked {
				notes = append(notes, "backed up there")
			}
			if s.Receiving {
				notes = append(notes, "sends backups here")
			}
			if !s.Requests {
				notes = append(notes, "too old for requests: update it, or use a receiving code")
			}
			line := fmt.Sprintf("%-24s %-14s %s", s.Name, s.Version, s.URL)
			if len(notes) > 0 {
				line += "  (" + strings.Join(notes, "; ") + ")"
			}
			fmt.Fprintln(a.Stdout, line)
		}
		return nil
	case pos[0] == "connect" && len(pos) == 3:
		chosen := splitList(*buckets)
		if len(chosen) == 0 {
			bs, err := c.ListBuckets(a.Ctx)
			if err != nil {
				return err
			}
			for _, b := range bs {
				chosen = append(chosen, b.Name)
			}
		}
		if len(chosen) == 0 {
			return fmt.Errorf("there is no bucket to send: create one, or name them with --buckets")
		}
		var req outgoing
		if err := c.Admin(a.Ctx, http.MethodPost, "/backup/links/request", nil, map[string]any{"address": pos[2],
			"buckets": chosen, "future": *future, "deletes": *deletes}, &req); err != nil {
			return err
		}
		if !a.JSON {
			fmt.Fprintf(a.Stdout, "Asked %s (%s) to keep backups of %s.\n\n  Number: %s\n\n"+
				"The Console of %s shows the request with a number (Topology). Approve it there if the number is the same.\n"+
				"Waiting up to %d minutes (Ctrl+C stops waiting here; the request stays: `pinion backup requests %s`)...\n",
				req.Peer, req.URL, strings.Join(chosen, ", "), req.Number, req.Peer, int(time.Until(req.Expires).Round(time.Minute).Minutes()), pos[1])
		}
		for req.State == "waiting" || req.State == "linking" {
			select {
			case <-a.Ctx.Done():
				return a.Ctx.Err()
			case <-time.After(2 * time.Second):
			}
			var rr struct {
				Requests []outgoing `json:"requests"`
			}
			if err := c.Admin(a.Ctx, http.MethodGet, "/backup/links/requests", nil, nil, &rr); err != nil {
				return err
			}
			found := false
			for _, o := range rr.Requests {
				if o.ID == req.ID {
					req, found = o, true
				}
			}
			if !found {
				return fmt.Errorf("the request is no longer listed on %s", pos[1])
			}
		}
		if a.JSON {
			a.printJSON(a.Stdout, req)
		}
		switch req.State {
		case "done":
			if !a.JSON {
				fmt.Fprintf(a.Stdout, "Approved: backups are sent to %s (link %s); `pinion backup status %s` shows the progress.\n", req.Peer, req.Link, pos[1])
			}
			return nil
		case "declined":
			return fmt.Errorf("%s declined the request", req.Peer)
		case "expired":
			return fmt.Errorf("nobody approved the request on %s in time", req.Peer)
		case "canceled":
			return fmt.Errorf("the request was canceled")
		}
		return fmt.Errorf("the backup was not set up: %s", req.LastError)
	case pos[0] == "requests" && len(pos) == 2:
		var in struct {
			Requests []struct {
				ID       string    `json:"id"`
				Name     string    `json:"name"`
				Version  string    `json:"version"`
				From     string    `json:"from"`
				Number   string    `json:"number"`
				Expires  time.Time `json:"expires"`
				Approved bool      `json:"approved"`
			} `json:"requests"`
		}
		var out struct {
			Requests []outgoing `json:"requests"`
		}
		if err := c.Admin(a.Ctx, http.MethodGet, "/backup/requests", nil, nil, &in); err != nil {
			return err
		}
		if err := c.Admin(a.Ctx, http.MethodGet, "/backup/links/requests", nil, nil, &out); err != nil {
			return err
		}
		if a.JSON {
			a.printJSON(a.Stdout, map[string]any{"incoming": in.Requests, "outgoing": out.Requests})
			return nil
		}
		if len(in.Requests) == 0 && len(out.Requests) == 0 {
			fmt.Fprintln(a.Stdout, "No requests.")
			return nil
		}
		for _, r := range in.Requests {
			state := "waiting for approval: `pinion backup approve " + pos[1] + " " + r.ID + "` if the number is the same as on " + r.Name
			if r.Approved {
				state = "approved"
			}
			fmt.Fprintf(a.Stdout, "From %s (%s, %s)  request %s  number %s  until %s\n  %s\n",
				r.Name, r.From, r.Version, r.ID, r.Number, r.Expires.Local().Format("15:04"), state)
		}
		for _, o := range out.Requests {
			fmt.Fprintf(a.Stdout, "To %s (%s)  request %s  number %s: %s", o.Peer, o.URL, o.ID, o.Number, o.State)
			if o.LastError != "" {
				fmt.Fprintf(a.Stdout, " (%s)", o.LastError)
			}
			fmt.Fprintln(a.Stdout)
		}
		return nil
	case (pos[0] == "approve" || pos[0] == "decline") && len(pos) == 3:
		p := "/backup/requests/" + url.PathEscape(pos[2])
		if pos[0] == "approve" {
			if err := c.Admin(a.Ctx, http.MethodPost, p+"/approve", nil, nil, nil); err != nil {
				return err
			}
			a.emit(map[string]any{"approved": pos[2]}, "Approved request "+pos[2]+": the sending server sets the backup up in a moment.")
			return nil
		}
		if err := c.Admin(a.Ctx, http.MethodDelete, p, nil, nil, nil); err != nil {
			return err
		}
		a.emit(map[string]any{"declined": pos[2]}, "Declined request "+pos[2]+".")
		return nil
	case pos[0] == "receive" && len(pos) == 2:
		var v struct {
			Code    string    `json:"code"`
			Expires time.Time `json:"expires"`
			URLs    []string  `json:"urls"`
		}
		if err := c.Admin(a.Ctx, http.MethodPost, "/backup/receive/code", nil, nil, &v); err != nil {
			return err
		}
		addr := ""
		if len(v.URLs) > 0 {
			addr = v.URLs[0]
		}
		a.emit(v, fmt.Sprintf("Receiving code: %s  (valid until %s, once)\n\n"+
			"On the server whose buckets are backed up, enter it in the Console (Protection > Set up a backup) or run:\n"+
			"  pinion backup pair ALIAS %s%s\n\nAddresses of this server: %s",
			v.Code, v.Expires.Local().Format("15:04"), v.Code, addressFlag(addr), strings.Join(v.URLs, " ")))
		return nil
	case pos[0] == "pair" && len(pos) >= 3:
		input := strings.Join(pos[2:], " ")
		var hello struct {
			Name    string   `json:"name"`
			Version string   `json:"version"`
			URL     string   `json:"url"`
			Pinned  bool     `json:"pinned"`
			Buckets []string `json:"buckets"`
		}
		if err := c.Admin(a.Ctx, http.MethodPost, "/backup/links/hello", nil, map[string]string{"code": input, "address": *address}, &hello); err != nil {
			return err
		}
		chosen := hello.Buckets
		if *buckets != "" {
			chosen = splitList(*buckets)
		}
		if len(chosen) == 0 {
			return fmt.Errorf("there is no bucket to send: create one, or name them with --buckets")
		}
		var link linkStatus
		if err := c.Admin(a.Ctx, http.MethodPost, "/backup/links", nil, map[string]any{"code": input, "address": hello.URL,
			"buckets": chosen, "future": *future, "deletes": *deletes}, &link); err != nil {
			return err
		}
		if a.JSON {
			a.printJSON(a.Stdout, link)
			return nil
		}
		fmt.Fprintf(a.Stdout, "Sending backups to %s (%s, %s)", link.Peer, link.Endpoint, hello.Version)
		if link.Pinned {
			fmt.Fprint(a.Stdout, ", its certificate pinned")
		}
		fmt.Fprintln(a.Stdout, ":")
		printLink(a, link)
		fmt.Fprintln(a.Stdout, "\nWhat the buckets hold is being sent; `pinion backup status "+pos[1]+"` shows the progress.")
		return nil
	case pos[0] == "status" && len(pos) == 2:
		var send struct {
			Links []linkStatus `json:"links"`
		}
		var recv struct {
			Links []struct {
				ID           string    `json:"id"`
				Source       string    `json:"source"`
				From         string    `json:"from"`
				LastReceived time.Time `json:"lastReceived"`
				Stopped      string    `json:"stopped"`
				Buckets      []struct {
					Source string `json:"source"`
					Bucket string `json:"bucket"`
				} `json:"buckets"`
			} `json:"links"`
		}
		if err := c.Admin(a.Ctx, http.MethodGet, "/backup/links", nil, nil, &send); err != nil {
			return err
		}
		if err := c.Admin(a.Ctx, http.MethodGet, "/backup/receive", nil, nil, &recv); err != nil {
			return err
		}
		if a.JSON {
			a.printJSON(a.Stdout, map[string]any{"sending": send.Links, "receiving": recv.Links})
			return nil
		}
		if len(send.Links) == 0 && len(recv.Links) == 0 {
			fmt.Fprintln(a.Stdout, "No backups between servers. `pinion backup nearby ALIAS` lists the servers on this network; `pinion backup connect ALIAS ADDRESS` asks one to keep them.")
			return nil
		}
		for _, l := range send.Links {
			fmt.Fprintf(a.Stdout, "Sending to %s (%s)  link %s\n", l.Peer, l.Endpoint, l.ID)
			printLink(a, l)
			fmt.Fprintln(a.Stdout)
		}
		for _, l := range recv.Links {
			state := "receiving"
			switch l.Stopped {
			case "here":
				state = "stopped here"
			case "sender":
				state = "stopped by the sender"
			}
			last := "nothing received since this server started"
			if !l.LastReceived.IsZero() {
				last = "last received " + l.LastReceived.Local().Format(time.DateTime)
			}
			fmt.Fprintf(a.Stdout, "Receiving from %s (%s)  link %s: %s, %s\n", l.Source, l.From, l.ID, state, last)
			for _, b := range l.Buckets {
				fmt.Fprintf(a.Stdout, "  %-30s -> %s\n", b.Source, b.Bucket)
			}
			fmt.Fprintln(a.Stdout)
		}
		return nil
	case pos[0] == "stop" && len(pos) == 3:
		if err := c.Admin(a.Ctx, http.MethodDelete, "/backup/links/"+url.PathEscape(pos[2]), nil, nil, nil); err != nil {
			return err
		}
		a.emit(map[string]any{"stopped": pos[2]}, "Stopped sending backups over link "+pos[2]+"; the backups already sent stay on the other server.")
		return nil
	case pos[0] == "stop-receiving" && len(pos) == 3:
		if err := c.Admin(a.Ctx, http.MethodDelete, "/backup/receive/"+url.PathEscape(pos[2]), nil, nil, nil); err != nil {
			return err
		}
		a.emit(map[string]any{"stopped": pos[2]}, "Stopped receiving over link "+pos[2]+": its keys no longer work; the data received stays.")
		return nil
	}
	return usagef("expected `pinion %s`", backupUsage)
}

func addressFlag(addr string) string {
	if addr == "" {
		return ""
	}
	return " --address " + addr
}

// outgoing is a request this server sent to keep its backups elsewhere.
type outgoing struct {
	ID        string    `json:"id"`
	Peer      string    `json:"peer"`
	URL       string    `json:"url"`
	Number    string    `json:"number"`
	Buckets   []string  `json:"buckets"`
	Expires   time.Time `json:"expires"`
	State     string    `json:"state"`
	LastError string    `json:"lastError,omitempty"`
	Link      string    `json:"link,omitempty"`
}

type linkStatus struct {
	ID       string `json:"id"`
	Peer     string `json:"peer"`
	Endpoint string `json:"endpoint"`
	Pinned   bool   `json:"pinned"`
	Buckets  []struct {
		Source    string `json:"source"`
		Bucket    string `json:"bucket"`
		State     string `json:"state"`
		Queued    int    `json:"queued"`
		Completed int64  `json:"completed"`
		LastError string `json:"lastError"`
		Pending   string `json:"pending"`
	} `json:"buckets"`
}

func printLink(a *App, l linkStatus) {
	for _, b := range l.Buckets {
		state := b.State
		switch b.State {
		case "sending":
			state = fmt.Sprintf("sending (%d left)", b.Queued)
		case "ok":
			state = "up to date"
		}
		fmt.Fprintf(a.Stdout, "  %-30s -> %-30s %s, %d sent\n", b.Source, b.Bucket, state, b.Completed)
		if why := b.LastError + b.Pending; why != "" && b.State != "ok" {
			fmt.Fprintf(a.Stdout, "    %s\n", why)
		}
	}
}
