// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/paps-jp/pinion/internal/clusterdir"
	"github.com/paps-jp/pinion/internal/console"
	"github.com/paps-jp/pinion/internal/ext"
	"github.com/paps-jp/pinion/internal/hooks"
	"github.com/paps-jp/pinion/internal/notify"
	"github.com/paps-jp/pinion/internal/oidc"
	"github.com/paps-jp/pinion/internal/otel"
	"github.com/paps-jp/pinion/internal/replication"
	"github.com/paps-jp/pinion/internal/search"
	"github.com/paps-jp/pinion/internal/server"
	"github.com/paps-jp/pinion/internal/storage/erasure"
	"github.com/paps-jp/pinion/internal/topology"
	"github.com/paps-jp/pinion/internal/version"
)

// Dev-mode defaults (documented; never used outside --dev).
const (
	devUser     = "pinionadmin"
	devPassword = "pinionadmin"
)

// env returns the first non-empty variable (PINION_* first, then MinIO
// compatible names).
func (a *App) env(names ...string) string {
	for _, n := range names {
		if v := a.Getenv(n); v != "" {
			return v
		}
	}
	return ""
}

// bundledPluginsDir returns the directory of the plugins shipped with
// Pinion: PINION_BUNDLED_PLUGINS_DIR, or plugins/ next to the executable;
// "" when PINION_BUNDLED_PLUGINS=off or there is none.
func (a *App) bundledPluginsDir() string {
	if v := strings.ToLower(a.env("PINION_BUNDLED_PLUGINS")); v == "off" || v == "0" || v == "false" {
		return ""
	}
	if d := a.env("PINION_BUNDLED_PLUGINS_DIR"); d != "" {
		return d
	}
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		exe = r
	}
	d := filepath.Join(filepath.Dir(exe), "plugins")
	if st, err := os.Stat(d); err != nil || !st.IsDir() {
		return ""
	}
	return d
}

// openID returns the OpenID Connect provider configured by
// PINION_IDENTITY_OPENID_* (or MINIO_IDENTITY_OPENID_*), or nil.
func (a *App) openID() *oidc.Provider {
	e := func(n string) string { return a.env("PINION_IDENTITY_OPENID_"+n, "MINIO_IDENTITY_OPENID_"+n) }
	if e("CONFIG_URL") == "" {
		return nil
	}
	return oidc.New(oidc.Config{
		ConfigURL: e("CONFIG_URL"), ClientID: e("CLIENT_ID"), ClientSecret: e("CLIENT_SECRET"),
		ClaimName: e("CLAIM_NAME"), RolePolicy: e("ROLE_POLICY"), Scopes: splitList(e("SCOPES")),
		RedirectURI: e("REDIRECT_URI"), UserClaim: a.env("PINION_IDENTITY_OPENID_USERNAME_CLAIM"),
	})
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' }) {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func randomString(n int) string {
	const chars = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnpqrstuvwxyz23456789"
	b := make([]byte, n)
	for i := range b {
		v, err := rand.Int(rand.Reader, big.NewInt(int64(len(chars))))
		if err != nil {
			panic(err)
		}
		b[i] = chars[v.Int64()]
	}
	return string(b)
}

type storedCredentials struct {
	AccessKey string `json:"accessKey"`
	SecretKey string `json:"secretKey"`
}

// rootCredentials resolves the root credentials: environment, then the
// credentials file, then newly generated ones (saved with mode 0600).
func (a *App) rootCredentials(dev bool) (user, pass, source string, err error) {
	user = a.env("PINION_ROOT_USER", "MINIO_ROOT_USER", "MINIO_ACCESS_KEY")
	pass = a.env("PINION_ROOT_PASSWORD", "MINIO_ROOT_PASSWORD", "MINIO_SECRET_KEY")
	if user != "" || pass != "" {
		if len(user) < 3 {
			return "", "", "", usagef("the root user must be at least 3 characters (PINION_ROOT_USER)")
		}
		if len(pass) < 8 {
			return "", "", "", usagef("the root password must be at least 8 characters (PINION_ROOT_PASSWORD)")
		}
		return user, pass, "environment", nil
	}
	if dev {
		return devUser, devPassword, "dev-default", nil
	}
	p := filepath.Join(a.configDir(), "credentials.json")
	raw, err := os.ReadFile(p)
	if err == nil {
		var c storedCredentials
		if err := json.Unmarshal(raw, &c); err != nil {
			return "", "", "", fmt.Errorf("parse %s: %w", p, err)
		}
		return c.AccessKey, c.SecretKey, p, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return "", "", "", err
	}
	c := storedCredentials{AccessKey: "admin", SecretKey: randomString(32)}
	if err := os.MkdirAll(a.configDir(), 0o700); err != nil {
		return "", "", "", err
	}
	raw, _ = json.MarshalIndent(c, "", "  ")
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		return "", "", "", err
	}
	return c.AccessKey, c.SecretKey, p + " (generated)", nil
}

func (a *App) logger(level string) *slog.Logger {
	var lvl slog.Level
	switch strings.ToLower(level) {
	case "debug":
		lvl = slog.LevelDebug
	case "warn":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		lvl = slog.LevelInfo
	}
	opts := &slog.HandlerOptions{Level: lvl}
	if strings.EqualFold(a.Getenv("PINION_LOG_FORMAT"), "json") || a.JSON {
		return slog.New(slog.NewJSONHandler(a.Stderr, opts))
	}
	return slog.New(slog.NewTextHandler(a.Stderr, opts))
}

func localURL(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "http://" + addr
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port)
}

// registerLocalAlias points the "local" alias at this server unless the user
// already uses that name for a different URL. An alias at one of replaces
// (earlier URLs of this server) is updated.
func (a *App) registerLocalAlias(url, user, pass, caFile string, replaces ...string) (bool, error) {
	cf, err := a.loadConfig()
	if err != nil {
		return false, err
	}
	if cur, ok := cf.Aliases["local"]; ok && cur.URL != url && !slices.Contains(replaces, cur.URL) {
		return false, nil
	}
	cf.Aliases["local"] = Alias{URL: url, AccessKey: user, SecretKey: pass, CAFile: caFile}
	return true, a.saveConfig(cf)
}

// sameDrives reports whether args (drive paths, possibly with ellipses) are
// the paths local, in the same order.
func sameDrives(args, local []string) bool {
	exp, err := topology.ExpandEllipses(args)
	if err != nil || len(exp) != len(local) || len(local) == 0 {
		return false
	}
	for i, p := range exp {
		abs, err := filepath.Abs(p)
		if err != nil || filepath.Clean(abs) != filepath.Clean(local[i]) {
			return false
		}
	}
	return true
}

// clusterDir returns the cluster directory: the flag, or ~/.pinion/cluster.
func (a *App) clusterDir(flag string) clusterdir.Dir {
	if flag != "" {
		return clusterdir.Dir{Path: flag}
	}
	return clusterdir.Dir{Path: filepath.Join(a.configDir(), "cluster")}
}

func clusterDirPath(d *clusterdir.Dir) string {
	if d == nil {
		return ""
	}
	return d.Path
}

func runServer(a *App, args []string) error {
	fl := newFlags()
	addr := fl.String("address", a.env("PINION_ADDRESS", "MINIO_ADDRESS"), "a")
	dev := fl.Bool("dev")
	buckets := fl.String("buckets", a.env("PINION_BUCKETS"))
	seed := fl.String("seed", a.env("PINION_SEED"))
	domain := fl.String("domain", a.env("PINION_DOMAIN", "MINIO_DOMAIN"))
	region := fl.String("region", a.env("PINION_REGION", "MINIO_REGION", "MINIO_SITE_REGION"))
	logLevel := fl.String("log-level", a.env("PINION_LOG_LEVEL"))
	consoleAddr := fl.String("console-address", a.env("PINION_CONSOLE_ADDRESS", "MINIO_CONSOLE_ADDRESS"))
	pluginsDir := fl.String("plugins-dir", a.env("PINION_PLUGINS_DIR"))
	certsDir := fl.String("certs-dir", a.env("PINION_CERTS_DIR", "MINIO_CERTS_DIR"), "S")
	selfSigned := fl.Bool("tls")
	noAlias := fl.Bool("no-alias")
	trashDefault := fl.String("trash-default", a.env("PINION_TRASH_DEFAULT"))
	clusterDirFlag := fl.String("cluster-dir", a.env("PINION_CLUSTER_DIR"))
	takeoverFlag := fl.String("minio-takeover", a.env("PINION_MINIO_TAKEOVER"))
	pos, err := fl.Parse(args)
	if err != nil {
		return err
	}
	var takeover []string
	if *takeoverFlag != "" {
		if takeover, err = topology.ExpandEllipses(strings.Fields(*takeoverFlag)); err != nil {
			return usagef("--minio-takeover: %v", err)
		}
	}
	// A cluster created with `pinion cluster init/join` provides the pool,
	// the listen port and the node certificates.
	var cdir *clusterdir.Dir
	var ccfg clusterdir.Config
	if tok := a.env("PINION_JOIN"); tok != "" && len(pos) == 0 && !a.clusterDir(*clusterDirFlag).Exists() {
		// A new node of a pool (containers): join, then run. "discover"
		// waits to be added from a cluster's Console instead of a token.
		d := a.clusterDir(*clusterDirFlag)
		if tok == "discover" {
			var err error
			if tok, err = a.waitForAdoption(splitList(a.env("PINION_JOIN_DRIVES")), *addr); err != nil {
				return err
			}
		}
		if err := a.joinPool(d, tok, splitList(a.env("PINION_JOIN_DRIVES")), a.env("PINION_ADVERTISE"), *addr); err != nil {
			return err
		}
	}
	var groups []int
	var standby []string
	if d := a.clusterDir(*clusterDirFlag); d.Exists() {
		if ccfg, err = d.Load(); err != nil {
			return err
		}
		cdir = &d
		if len(pos) > 0 && !strings.Contains(pos[0], "://") {
			// The drive paths a server ran with before `pinion cluster init`
			// made it the first node of a cluster stand for the cluster's list.
			if !sameDrives(pos, ccfg.LocalDrives) {
				return fmt.Errorf("this machine is a node of cluster %s (%s): start it with `pinion server` and no drive arguments", ccfg.ClusterID, d.Path)
			}
			pos = nil
		}
		if len(pos) == 0 {
			pos = ccfg.Pool
			groups = ccfg.Groups
			standby = ccfg.Drives
		}
		if *addr == "" {
			if u, err := url.Parse(ccfg.Self); err == nil {
				*addr = ":" + u.Port()
			}
		}
	} else if *clusterDirFlag != "" {
		return fmt.Errorf("%s holds no cluster (run `pinion cluster init` or `pinion cluster join`)", *clusterDirFlag)
	}
	if *addr == "" {
		*addr = ":9000"
	}
	if *region == "" {
		*region = "us-east-1"
	}
	if !*dev && a.env("PINION_DEV") == "1" {
		*dev = true
	}
	log := a.logger(*logLevel)
	// The console listens on :9001 by default; when that port is taken and
	// no address was asked for, the server starts without it.
	consoleExplicit := *consoleAddr != ""
	if !consoleExplicit {
		*consoleAddr = ":9001"
	}
	if b := strings.ToLower(a.env("PINION_BROWSER", "MINIO_BROWSER")); b == "off" || b == "0" || strings.EqualFold(*consoleAddr, "off") {
		*consoleAddr = ""
	}

	drives := pos
	if len(drives) == 0 {
		drives = splitList(a.env("PINION_VOLUMES", "MINIO_VOLUMES"))
	}
	if groups == nil {
		if groups, err = driveGroups(drives); err != nil {
			return usagef("%v", err)
		}
	}
	drives, err = topology.ExpandEllipses(drives)
	if err != nil {
		return usagef("%v", err)
	}
	var cleanup func()
	switch {
	case *dev && len(drives) == 0:
		tmp, err := os.MkdirTemp("", "pinion-dev-")
		if err != nil {
			return err
		}
		drives = []string{tmp}
		cleanup = func() { _ = os.RemoveAll(tmp) }
	case len(drives) == 0:
		drives = []string{filepath.Join(a.configDir(), "data")}
	}
	if cleanup != nil {
		defer cleanup()
	}
	kmsKey := a.env("PINION_KMS_SECRET_KEY", "MINIO_KMS_SECRET_KEY")
	var user, pass, credSource string
	if cdir != nil && a.env("PINION_ROOT_USER", "MINIO_ROOT_USER", "MINIO_ACCESS_KEY") == "" {
		// A node that joined with `pinion join` received the deployment's
		// root credentials (and KMS key).
		s, ok, err := cdir.Secrets()
		if err != nil {
			return err
		}
		if ok {
			user, pass, credSource = s.RootUser, s.RootPassword, filepath.Join(cdir.Path, "secrets.json")
			if kmsKey == "" {
				kmsKey = s.KMSSecretKey
			}
		}
	}
	if user == "" {
		if user, pass, credSource, err = a.rootCredentials(*dev); err != nil {
			return err
		}
	}
	fsync := !*dev
	if v := a.env("PINION_FSYNC"); v != "" {
		fsync = v == "1" || strings.EqualFold(v, "true") || strings.EqualFold(v, "on")
	}
	noMetaLog, err := parseMetaLog(a.env("PINION_META_LOG"))
	if err != nil {
		return err
	}
	noLAN, err := parseOnOff("PINION_LAN_DISCOVERY", a.env("PINION_LAN_DISCOVERY"))
	if err != nil {
		return err
	}
	pack, err := parsePack(a.env("PINION_PACK"))
	if err != nil {
		return err
	}
	inlineMax, err := parseInlineMax(a.env("PINION_INLINE_MAX"))
	if err != nil {
		return err
	}
	bitrotSHA256, err := parseBitrotHash(a.env("PINION_BITROT_HASH"))
	if err != nil {
		return err
	}

	trashDays := 0
	if *trashDefault != "" {
		if trashDays, err = parseDays(*trashDefault); err != nil {
			return usagef("--trash-default: %v", err)
		}
	}
	scanEvery := time.Hour
	if v := a.env("PINION_SCANNER_INTERVAL"); v != "" {
		if scanEvery, err = time.ParseDuration(v); err != nil {
			return usagef("PINION_SCANNER_INTERVAL: %v", err)
		}
	}
	hooks, err := a.writeHooks()
	if err != nil {
		return usagef("%v", err)
	}
	healEvery := 24 * time.Hour
	if v := a.env("PINION_HEAL_INTERVAL"); v != "" {
		if healEvery, err = time.ParseDuration(v); err != nil {
			return usagef("PINION_HEAL_INTERVAL: %v", err)
		}
	}
	serverName, serverURL, err := serverIdentity(a.env("PINION_SERVER_NAME"), a.env("PINION_SERVER_URL"))
	if err != nil {
		return err
	}
	replWorkers, replQueue := 0, 0
	if v := a.env("PINION_REPLICATION_WORKERS"); v != "" {
		if replWorkers, err = strconv.Atoi(v); err != nil || replWorkers < 1 || replWorkers > replication.MaxShards {
			return usagef("PINION_REPLICATION_WORKERS: expected a number from 1 to %d", replication.MaxShards)
		}
	}
	if v := a.env("PINION_REPLICATION_QUEUE_LIMIT"); v != "" {
		if replQueue, err = strconv.Atoi(v); err != nil || replQueue < 1 {
			return usagef("PINION_REPLICATION_QUEUE_LIMIT: expected a number of 1 or more")
		}
	}
	parity := 0
	if v := a.env("PINION_STORAGE_CLASS_STANDARD", "MINIO_STORAGE_CLASS_STANDARD"); v != "" {
		if parity, err = erasure.ParseStorageClass(v); err != nil {
			return usagef("PINION_STORAGE_CLASS_STANDARD: %v", err)
		}
	}
	ctx, stop := signal.NotifyContext(a.Ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	// Listen first: in a distributed pool the other nodes must reach this
	// node's drives while the pool format is negotiated. Until the server is
	// ready, the gate answers S3 requests with 503.
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", *addr, err)
	}
	tlsCfg, tlsInfo, caFile, err := a.serverTLS(*certsDir, *selfSigned, *dev)
	if err != nil {
		ln.Close()
		return err
	}
	var rpcTLS *tls.Config
	gate := server.NewGate()
	if cdir != nil {
		// Mutual TLS between nodes with the cluster certificates.
		ctls, err := cdir.ServerTLS()
		if err != nil {
			ln.Close()
			return err
		}
		if tlsCfg == nil {
			tlsCfg, caFile = ctls, cdir.CAFile()
			tlsInfo = "cluster certificate (CA " + cdir.CAFile() + ")"
		} else {
			tlsCfg.ClientAuth, tlsCfg.ClientCAs = ctls.ClientAuth, ctls.ClientCAs
		}
		if rpcTLS, err = cdir.ClientTLS(); err != nil {
			ln.Close()
			return err
		}
		gate.RequireClientCert = true
	} else if tlsCfg != nil {
		if rpcTLS, err = server.RPCClientTLS(tlsCfg, *certsDir); err != nil {
			ln.Close()
			return err
		}
	}
	mainSrv := &http.Server{Handler: gate, ReadHeaderTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute}
	server.ConfigureHTTP2(mainSrv)
	errc := make(chan error, 2)
	go func() {
		if tlsCfg != nil {
			mainSrv.TLSConfig = tlsCfg
			errc <- mainSrv.ServeTLS(ln, "", "")
			return
		}
		errc <- mainSrv.Serve(ln)
	}()
	if ccfg.Witness {
		// A witness: the metadata group and the lock service, no storage.
		wit, err := server.NewWitness(ctx, server.Config{Drives: drives, DriveGroups: groups, Witness: ccfg.Self, Address: ln.Addr().String(),
			Gate: gate, RPCTLS: rpcTLS, ClusterDir: clusterDirPath(cdir), Bootstrap: ccfg.Bootstrap, RootUser: user, RootPassword: pass, Fsync: fsync, Log: log})
		if err != nil {
			_ = mainSrv.Close()
			return err
		}
		defer wit.Close()
		a.emit(map[string]any{"status": "ready", "witness": ccfg.Self, "version": version.Version},
			fmt.Sprintf("Pinion %s: witness %s of cluster %s.\nIt holds no data: it votes in the cluster metadata and holds locks, so that the other machines keep a majority when one stops.",
				version.Version, ccfg.Self, ccfg.ClusterID))
		select {
		case err := <-errc:
			return err
		case <-ctx.Done():
		}
		sctx, cancel := context.WithTimeout(context.Background(), server.ShutdownTimeout)
		defer cancel()
		return mainSrv.Shutdown(sctx)
	}
	idp := a.openID()
	var tlsCert []byte // what the S3 port presents: a backup pairing states it
	if tlsCfg != nil && len(tlsCfg.Certificates) > 0 && len(tlsCfg.Certificates[0].Certificate) > 0 {
		tlsCert = tlsCfg.Certificates[0].Certificate[0]
	}
	inst, err := server.New(ctx, server.Config{
		TLSCert: tlsCert,
		OIDC:    idp, Dev: *dev, PluginsDir: *pluginsDir, BundledPluginsDir: a.bundledPluginsDir(), KMSPlugin: a.env("PINION_KMS_PLUGIN"),
		Drives: drives, DriveGroups: groups, Address: ln.Addr().String(), Gate: gate, RPCTLS: rpcTLS, ClusterDir: clusterDirPath(cdir), Bootstrap: ccfg.Bootstrap, Standby: standby, Converted: ccfg.Converted,
		Telemetry:    a.telemetry(log),
		KMSSecretKey: kmsKey, AllowInsecureSSEC: *dev || a.env("PINION_SSEC_INSECURE") == "1",
		Parity: parity, Chaos: *dev || a.env("PINION_CHAOS") == "1", HealInterval: healEvery, RootUser: user, RootPassword: pass, RootPasswordOld: a.env("PINION_ROOT_PASSWORD_OLD", "MINIO_ROOT_PASSWORD_OLD"), Region: *region,
		Domains: splitList(*domain), Buckets: splitList(*buckets), SeedDir: *seed,
		Fsync: fsync, InlineMax: inlineMax, BitrotSHA256: bitrotSHA256, NoMetaLog: noMetaLog, Pack: pack, EventLog: a.env("PINION_EVENT_LOG") == "1", Log: log,
		ReplicationWorkers: replWorkers, ReplicationQueueLimit: replQueue,
		ServerName: serverName, ServerURL: serverURL, NoLANDiscovery: noLAN,
		ScannerInterval: scanEvery, TrashDefaultDays: trashDays, CORSAllowAll: a.env("PINION_CORS_ALLOW_ALL") == "1",
		MetricsAuth:   metricsAuth(a.env("PINION_PROMETHEUS_AUTH_TYPE", "MINIO_PROMETHEUS_AUTH_TYPE"), a.env("PINION_PROMETHEUS_TOKEN")),
		MetricsToken:  a.env("PINION_PROMETHEUS_TOKEN"),
		NotifyTargets: a.notifyTargets(), Hooks: hooks, MinIOTakeover: takeover,
	})
	if err != nil {
		_ = mainSrv.Close()
		return explainPermission(err)
	}
	// After the HTTP servers stop: the storage flushes its indexes and,
	// with the meta log, checkpoints it, so the next start has nothing to
	// replay.
	defer inst.Close()
	gate.Ready(inst.Handler)
	loopback := localURL(ln.Addr().String())
	url := loopback
	if tlsCfg != nil {
		url = "https" + strings.TrimPrefix(url, "http")
	}
	if cdir != nil && caFile == cdir.CAFile() && ccfg.Self != "" {
		// The cluster certificate names the node's advertised address, not
		// 127.0.0.1.
		url = ccfg.Self
	}
	aliasSet := false
	if !*noAlias {
		// The alias this server registered under another scheme or address
		// (before TLS or the cluster certificate) is replaced.
		if aliasSet, err = a.registerLocalAlias(url, user, pass, caFile, loopback, "https"+strings.TrimPrefix(loopback, "http")); err != nil {
			log.Warn("could not register the \"local\" alias", "err", err)
		}
	}
	var cln net.Listener
	consoleURL := ""
	if *consoleAddr != "" {
		if cln, err = net.Listen("tcp", *consoleAddr); err != nil {
			if consoleExplicit {
				_ = mainSrv.Close()
				return fmt.Errorf("listen on %s (console): %w", *consoleAddr, err)
			}
			log.Warn("the web console is disabled: its port is in use (set --console-address)", "address", *consoleAddr, "err", err)
			cln = nil
		} else {
			consoleURL = localURL(cln.Addr().String())
			inst.SetConsoleAddress(cln.Addr().String()) // for the topology
			if tlsCfg != nil {
				consoleURL = "https" + strings.TrimPrefix(consoleURL, "http")
			}
		}
	}
	a.printBanner(inst, url, consoleURL, user, pass, credSource, *dev, aliasSet, tlsInfo)

	inst.Start(ctx)
	servers := []*http.Server{mainSrv}
	if cln != nil {
		ch := console.New(inst.Handler, inst.IAM, *region, log)
		ch.OIDC = idp
		cs := &http.Server{Handler: ch,
			ReadHeaderTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute}
		servers = append(servers, cs)
		go func() {
			if tlsCfg != nil {
				cs.TLSConfig = tlsCfg
				errc <- cs.ServeTLS(cln, "", "")
				return
			}
			errc <- cs.Serve(cln)
		}()
	}
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	log.Info("shutting down")
	inst.HandOver() // while this node still answers the others
	sctx, cancel := context.WithTimeout(context.Background(), server.ShutdownTimeout)
	defer cancel()
	for _, hs := range servers {
		if err := hs.Shutdown(sctx); err != nil {
			return err
		}
	}
	return nil
}

func (a *App) printBanner(inst *server.Instance, url, consoleURL, user, pass, credSource string, dev, aliasSet bool, tlsInfo string) {
	prot := inst.Protection()
	if a.JSON {
		v := map[string]any{
			"status": "ready", "version": version.Version, "endpoint": url, "dataDir": inst.Drive,
			"rootUser": user, "credentials": credSource, "dev": dev,
			"health": url + "/minio/health/ready", "protectionLevel": prot.Level,
			"drives": inst.Drives,
		}
		if inst.Erasure != nil {
			v["erasure"] = inst.Erasure
		}
		if nodes := inst.Nodes(); len(nodes) > 0 {
			v["nodes"] = nodes
		}
		if consoleURL != "" {
			v["console"] = consoleURL
		}
		if tlsInfo != "" {
			v["tls"] = tlsInfo
		}
		if dev {
			v["rootPassword"] = pass
		}
		if aliasSet {
			v["alias"] = "local"
		}
		a.printJSON(a.Stdout, v)
		return
	}
	w := a.Stdout
	fmt.Fprintf(w, "Pinion %s  (S3 compatible, MinIO compatible)\n", version.Version)
	if dev {
		fmt.Fprintln(w, "  DEV MODE   : data is temporary and deleted on exit; fsync disabled")
	}
	fmt.Fprintf(w, "  S3 API     : %s\n", url)
	if consoleURL != "" {
		fmt.Fprintf(w, "  Console    : %s\n", consoleURL)
	}
	if e := inst.Erasure; e != nil {
		if len(e.Pools) > 0 {
			fmt.Fprintf(w, "  Data       : %d drives in %d pools, %d set(s) (%s ...)\n", len(inst.Drives), len(e.Pools), e.Sets, inst.Drive)
			for _, p := range e.Pools {
				fmt.Fprintf(w, "  Pool %-6d: %d drives, %d set(s) of %d, EC:%d, %s\n", p.Index, p.Drives, p.Sets, p.SetSize, p.Parity, p.State)
			}
		} else {
			fmt.Fprintf(w, "  Data       : %d drives, %d set(s) of %d, EC:%d (%s ...)\n", len(inst.Drives), e.Sets, e.SetSize, e.Parity, inst.Drive)
		}
		for _, d := range e.FreshDrives {
			fmt.Fprintf(w, "  New drive  : %s (empty; formatted as a replacement, needs healing)\n", d)
		}
	} else {
		fmt.Fprintf(w, "  Data       : %s\n", inst.Drive)
	}
	if inst.Takeover != nil {
		fmt.Fprintf(w, "  MinIO      : deployment %s served in place (read-only; changes go to the data directory)\n", inst.Takeover.LowerDeployment())
	}
	for i, n := range inst.Nodes() {
		if n.Self {
			fmt.Fprintf(w, "  Nodes      : %d (this is node%d, %s)\n", len(inst.Nodes()), i+1, n.URL)
		}
	}
	if tlsInfo != "" {
		fmt.Fprintf(w, "  TLS        : %s\n", tlsInfo)
	}
	fmt.Fprintf(w, "  Root user  : %s\n", user)
	if dev || strings.HasSuffix(credSource, "(generated)") {
		fmt.Fprintf(w, "  Password   : %s\n", pass)
	}
	fmt.Fprintf(w, "  Credentials: %s\n", credSource)
	fmt.Fprintf(w, "  Health     : %s/minio/health/ready\n", url)
	fmt.Fprintf(w, "  Protection : level %d - %s\n", prot.Level, prot.Summary)
	if aliasSet {
		fmt.Fprintln(w, "  Next step  : pinion mb local/my-bucket   (alias \"local\" points to this server)")
	}
}

// parseDays parses "7", "7d" or "168h" as a number of days.
func parseDays(v string) (int, error) {
	v = strings.TrimSpace(v)
	if strings.HasSuffix(v, "h") {
		d, err := time.ParseDuration(v)
		if err != nil || d < 24*time.Hour || d%(24*time.Hour) != 0 {
			return 0, fmt.Errorf("%q is not a whole number of days", v)
		}
		return int(d / (24 * time.Hour)), nil
	}
	n, err := strconv.Atoi(strings.TrimSuffix(v, "d"))
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("%q is not a positive number of days (e.g. 7d)", v)
	}
	return n, nil
}

// serverTLS resolves the TLS setup: PINION_TLS_CERT/PINION_TLS_KEY, then
// --certs-dir (MinIO layout), then <config>/certs if present, then a
// self-signed development certificate with --tls. It returns the CA file
// clients should trust for self-signed certificates.
func (a *App) serverTLS(certsDir string, selfSigned, dev bool) (*tls.Config, string, string, error) {
	var files server.TLSFiles
	found := false
	caFile := ""
	switch {
	case a.env("PINION_TLS_CERT") != "" || a.env("PINION_TLS_KEY") != "":
		files = server.TLSFiles{Cert: a.env("PINION_TLS_CERT"), Key: a.env("PINION_TLS_KEY")}
		found = true
	case certsDir != "":
		f, ok, err := server.FindCerts(certsDir)
		if err != nil {
			return nil, "", "", err
		}
		if !ok {
			return nil, "", "", fmt.Errorf("no public.crt/private.key in %s", certsDir)
		}
		files, found = f, true
	default:
		if f, ok, err := server.FindCerts(filepath.Join(a.configDir(), "certs")); err != nil {
			return nil, "", "", err
		} else if ok {
			files, found = f, true
		}
	}
	if !found && selfSigned {
		dir := filepath.Join(a.configDir(), "certs-dev")
		f, err := server.SelfSigned(dir)
		if err != nil {
			return nil, "", "", err
		}
		files, found, caFile = f, true, f.Cert
		if !dev {
			a.logger("").Warn("using a self-signed certificate; use --certs-dir with a real certificate in production")
		}
	}
	if !found {
		return nil, "", "", nil
	}
	cfg, leaf, err := server.TLSConfig(files)
	if err != nil {
		return nil, "", "", err
	}
	info := fmt.Sprintf("%s (expires %s, sha256 %s...)", files.Cert, leaf.NotAfter.Format("2006-01-02"), server.Fingerprint(leaf)[:16])
	if days := time.Until(leaf.NotAfter).Hours() / 24; days < 30 {
		a.logger("").Warn("the TLS certificate expires soon", "days", int(days), "file", files.Cert)
	}
	return cfg, info, caFile, nil
}

// metricsAuth picks the metrics authentication mode.
func metricsAuth(typ, token string) string {
	switch {
	case typ == "public":
		return "public"
	case token != "":
		return "bearer"
	}
	return ""
}

// driveGroups returns the number of drives of each argument group: an
// argument with an ellipsis is a group, consecutive plain arguments form
// one. Drives of a group beyond the existing pools become a new pool.
func driveGroups(args []string) ([]int, error) {
	var out []int
	plain := false
	for _, a := range args {
		exp, err := topology.ExpandEllipses([]string{a})
		if err != nil {
			return nil, err
		}
		if len(exp) == 1 && exp[0] == a {
			if plain {
				out[len(out)-1]++
				continue
			}
			plain = true
			out = append(out, 1)
			continue
		}
		plain = false
		out = append(out, len(exp))
	}
	return out, nil
}

// notifyTargets reads webhook targets from PINION_NOTIFY_WEBHOOK_* (and the
// MinIO names MINIO_NOTIFY_WEBHOOK_*): ENABLE[_ID]=on, ENDPOINT[_ID],
// AUTH_TOKEN[_ID]. Without an ID suffix the target ID is "_".
func (a *App) notifyTargets() []notify.Target {
	// <PREFIX>_<FIELD>[_<ID>] for PINION_NOTIFY_* and MINIO_NOTIFY_*.
	kinds := map[string][]string{
		"WEBHOOK": {"ENABLE", "ENDPOINT", "AUTH_TOKEN"},
		"KAFKA": {"ENABLE", "BROKERS", "TOPIC", "SASL_USERNAME", "SASL_PASSWORD", "SASL_MECHANISM", "SASL",
			"TLS_SKIP_VERIFY", "TLS"},
		"NATS": {"ENABLE", "ADDRESS", "SUBJECT", "USERNAME", "PASSWORD", "TOKEN", "TLS_SKIP_VERIFY", "TLS", "JETSTREAM"},
		// Longer names before their prefixes (EXCHANGE_TYPE before EXCHANGE).
		"ELASTICSEARCH": {"ENABLE", "URL", "INDEX", "FORMAT", "USERNAME", "PASSWORD", "QUEUE_DIR", "QUEUE_LIMIT", "COMMENT"},
		"REDIS":         {"ENABLE", "ADDRESS", "KEY", "FORMAT", "USER", "PASSWORD", "TLS", "QUEUE_DIR", "QUEUE_LIMIT", "COMMENT"},
		"MQTT": {"ENABLE", "BROKER", "TOPIC", "QOS", "USERNAME", "PASSWORD", "KEEP_ALIVE_INTERVAL", "RECONNECT_INTERVAL",
			"QUEUE_DIR", "QUEUE_LIMIT", "COMMENT"},
		"AMQP": {"ENABLE", "URL", "EXCHANGE_TYPE", "EXCHANGE", "ROUTING_KEY", "MANDATORY", "DURABLE", "NO_WAIT", "INTERNAL",
			"AUTO_DELETED", "DELIVERY_MODE", "PUBLISHER_CONFIRMS", "QUEUE_DIR", "QUEUE_LIMIT", "COMMENT"},
		"POSTGRES": {"ENABLE", "CONNECTION_STRING", "TABLE", "FORMAT", "MAX_OPEN_CONNECTIONS", "QUEUE_DIR", "QUEUE_LIMIT", "COMMENT"},
	}
	found := map[[2]string]map[string]string{} // (kind, id) -> field -> value
	for _, kv := range a.Environ() {
		k, v, _ := strings.Cut(kv, "=")
		for kind, fields := range kinds {
			for _, prefix := range []string{"PINION_NOTIFY_" + kind + "_", "MINIO_NOTIFY_" + kind + "_"} {
				rest, ok := strings.CutPrefix(k, prefix)
				if !ok {
					continue
				}
				// Longest field names first (SASL_USERNAME before SASL).
				for _, field := range fields {
					if rest != field && !strings.HasPrefix(rest, field+"_") {
						continue
					}
					id := strings.ToLower(strings.TrimPrefix(strings.TrimPrefix(rest, field), "_"))
					if id == "" {
						id = "_"
					}
					key := [2]string{kind, id}
					if found[key] == nil {
						found[key] = map[string]string{}
					}
					found[key][field] = v
					break
				}
			}
		}
	}
	on := func(v string) bool { return v == "on" || v == "true" || v == "1" }
	var out []notify.Target
	for key, f := range found {
		if !on(f["ENABLE"]) {
			continue
		}
		id := key[1]
		switch key[0] {
		case "WEBHOOK":
			if f["ENDPOINT"] != "" {
				out = append(out, notify.Target{ID: id, Endpoint: f["ENDPOINT"], AuthToken: f["AUTH_TOKEN"]})
			}
		case "KAFKA":
			kt := &notify.KafkaTarget{Brokers: splitList(f["BROKERS"]), Topic: f["TOPIC"], TLS: on(f["TLS"]), TLSSkipVerify: on(f["TLS_SKIP_VERIFY"])}
			if on(f["SASL"]) || f["SASL_USERNAME"] != "" {
				kt.Username, kt.Password = f["SASL_USERNAME"], f["SASL_PASSWORD"]
				switch strings.ToLower(f["SASL_MECHANISM"]) {
				case "", "plain":
					kt.SASLMechanism = "PLAIN"
				case "sha256", "scram-sha-256":
					kt.SASLMechanism = "SCRAM-SHA-256"
				case "sha512", "scram-sha-512":
					kt.SASLMechanism = "SCRAM-SHA-512"
				default:
					kt.SASLMechanism = strings.ToUpper(f["SASL_MECHANISM"])
				}
			}
			out = append(out, notify.Target{ID: id, Type: notify.TypeKafka, Kafka: kt})
		case "NATS":
			out = append(out, notify.Target{ID: id, Type: notify.TypeNATS, NATS: &notify.NATSTarget{
				Address: f["ADDRESS"], Subject: f["SUBJECT"], Username: f["USERNAME"], Password: f["PASSWORD"], Token: f["TOKEN"],
				TLS: on(f["TLS"]), TLSSkipVerify: on(f["TLS_SKIP_VERIFY"]), JetStream: on(f["JETSTREAM"])}})
		case "ELASTICSEARCH":
			out = append(out, notify.Target{ID: id, Type: notify.TypeElasticsearch, Elasticsearch: &notify.ElasticsearchTarget{
				URL: f["URL"], Index: f["INDEX"], Format: f["FORMAT"], Username: f["USERNAME"], Password: f["PASSWORD"]}})
		case "REDIS":
			out = append(out, notify.Target{ID: id, Type: notify.TypeRedis, Redis: &notify.RedisTarget{
				Address: f["ADDRESS"], Key: f["KEY"], Format: f["FORMAT"], Username: f["USER"], Password: f["PASSWORD"], TLS: on(f["TLS"])}})
		case "MQTT":
			mt := &notify.MQTTTarget{Broker: f["BROKER"], Topic: f["TOPIC"], Username: f["USERNAME"], Password: f["PASSWORD"]}
			if f["QOS"] == "1" {
				mt.QoS = 1
			}
			if d, err := time.ParseDuration(f["KEEP_ALIVE_INTERVAL"]); err == nil {
				mt.KeepAlive = d
			}
			out = append(out, notify.Target{ID: id, Type: notify.TypeMQTT, MQTT: mt})
		case "AMQP":
			at := &notify.AMQPTarget{URL: f["URL"], Exchange: f["EXCHANGE"], ExchangeType: f["EXCHANGE_TYPE"], RoutingKey: f["ROUTING_KEY"],
				Mandatory: on(f["MANDATORY"]), Durable: on(f["DURABLE"]), NoWait: on(f["NO_WAIT"]), Internal: on(f["INTERNAL"]),
				AutoDeleted: on(f["AUTO_DELETED"]), PublisherConfirms: on(f["PUBLISHER_CONFIRMS"])}
			if n, err := strconv.Atoi(f["DELIVERY_MODE"]); err == nil && (n == 1 || n == 2) {
				at.DeliveryMode = uint8(n)
			}
			out = append(out, notify.Target{ID: id, Type: notify.TypeAMQP, AMQP: at})
		case "POSTGRES":
			out = append(out, notify.Target{ID: id, Type: notify.TypePostgres, Postgres: &notify.PostgresTarget{
				ConnectionString: f["CONNECTION_STRING"], Table: f["TABLE"], Format: f["FORMAT"]}})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// writeHooks reads the PUT webhook hook from PINION_HOOK_PUT_*.
func (a *App) writeHooks() ([]ext.WriteHook, error) {
	ep := a.env("PINION_HOOK_PUT_ENDPOINT")
	if ep == "" {
		return nil, nil
	}
	to := 2 * time.Second
	if v := a.env("PINION_HOOK_TIMEOUT"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return nil, fmt.Errorf("PINION_HOOK_TIMEOUT: %v", err)
		}
		to = d
	}
	mode := a.env("PINION_HOOK_FAIL")
	if mode != "" && mode != "open" && mode != "closed" {
		return nil, fmt.Errorf("PINION_HOOK_FAIL must be open or closed")
	}
	return []ext.WriteHook{&hooks.Webhook{ID: "put", Endpoint: ep, AuthToken: a.env("PINION_HOOK_PUT_AUTH_TOKEN"),
		Buckets: splitList(a.env("PINION_HOOK_PUT_BUCKETS")), Prefix: a.env("PINION_HOOK_PUT_PREFIX"), Timeout: to, Open: mode == "open"}}, nil
}

// telemetry configures OpenTelemetry export from the OTEL_* variables.
func (a *App) telemetry(log *slog.Logger) *otel.Telemetry {
	cfg, ok := otel.FromEnv(a.Getenv, version.Version)
	if !ok {
		return nil
	}
	return otel.New(cfg, log)
}

// parseMetaLog parses PINION_META_LOG: empty or on for the default (the
// meta log where it is supported), off to sync each meta.json on its own.
// It returns whether the meta log is off.
func parseMetaLog(v string) (bool, error) { return parseOnOff("PINION_META_LOG", v) }

// parseOnOff parses a setting that is on unless set to off; it returns true
// for off.
func parseOnOff(name, v string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "on", "1", "true":
		return false, nil
	case "off", "0", "false":
		return true, nil
	}
	return false, fmt.Errorf("%s=%q: use on or off", name, v)
}

// parsePack parses PINION_PACK: empty or off for the default (a directory
// and meta.json per key), on to keep the metadata of new small keys in the
// key index's log (single drive; the drive becomes format v5 for good).
func parsePack(v string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "off", "0", "false":
		return false, nil
	case "on", "1", "true":
		return true, nil
	}
	return false, fmt.Errorf("PINION_PACK=%q: use on or off", v)
}

// parseInlineMax parses PINION_INLINE_MAX: empty for the default, 0 or off
// to store every object in data files, or a size (16KiB, 4096).
func parseInlineMax(v string) (int64, error) {
	switch v = strings.TrimSpace(v); {
	case v == "":
		return 0, nil
	case v == "0" || strings.EqualFold(v, "off"):
		return -1, nil
	}
	n, err := search.ParseSize(v)
	if err != nil || n < 1 || n > 1<<20 {
		return 0, fmt.Errorf("PINION_INLINE_MAX: %q is not a size between 1 byte and 1MiB (or 0 to turn inline data off)", v)
	}
	return int64(n), nil
}

// parseBitrotHash parses PINION_BITROT_HASH: empty or crc32c for CRC-32C
// (the default), sha256 for the hash older builds read. It returns whether
// new shard files use SHA-256.
func parseBitrotHash(v string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "crc32c":
		return false, nil
	case "sha256":
		return true, nil
	}
	return false, fmt.Errorf("PINION_BITROT_HASH=%q: use crc32c or sha256", v)
}

// serverIdentity checks PINION_SERVER_NAME (the name the server gives
// itself, at most 63 characters) and PINION_SERVER_URL (the S3 endpoint
// other machines reach it by: http or https, a host, nothing else).
func serverIdentity(name, rawURL string) (string, string, error) {
	name = strings.TrimSpace(name)
	if len([]rune(name)) > 63 || strings.ContainsFunc(name, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return "", "", usagef("PINION_SERVER_NAME: expected a name of at most 63 characters without control characters")
	}
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return name, "", nil
	}
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return "", "", usagef("PINION_SERVER_URL: expected http://HOST[:PORT] or https://HOST[:PORT], without a path, a query or credentials")
	}
	return name, u.Scheme + "://" + u.Host, nil
}
