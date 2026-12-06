// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const backupUsage = `backup receive ALIAS   (show a receiving code: valid 15 minutes, once)
       pinion backup pair ALIAS CODE [--address URL] [--buckets a,b] [--future] [--deletes]
       pinion backup status ALIAS | stop ALIAS LINK | stop-receiving ALIAS LINK`

// runBackup sets up backups between Pinion servers with a receiving code:
// the receiving server shows the code, the sending server pairs with it.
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
			fmt.Fprintln(a.Stdout, "No backups between servers. On the server that keeps them, run `pinion backup receive ALIAS`.")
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
