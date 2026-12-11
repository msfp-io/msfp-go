// Command share-folder is a small MSFP host: one server, its records in
// JSON files, sharing a folder of films and series (folder.go) with the
// servers it pairs with by hand, and playing theirs.
//
// Two of them on one machine:
//
//	go run . -address https://127.0.0.1:8441 -listen :8441 -data a -folder ~/videos -loopback
//	go run . -address https://127.0.0.1:8442 -listen :8442 -data b -loopback
//
// Then type "code" in the first, "redeem <code>" in the second, and
// "accept <id>" in the first. "peers" lists them (and, when the last
// reading of a peer's titles failed, why), "end <id>" ends one.
// "offer <id>" shares the folder with a peer; on the other side, "want
// <id>" reads them, "titles <id>" lists them, "play <id> <key>" prints a
// URL that curl -k or ffplay -tls_verify 0 plays through this server
// (anyone who has it may, for as long as the playback lasts: an example,
// not a viewer's page), "pause <playback>" and "resume <playback>" say
// the viewer paused or resumed, "stop <playback>" ends it. Until then the
// playback is reported to the peer every minute, which ends one it hears
// nothing of for 2 minutes. "rescan" tells the engine the folder changed.
//
// What a peer may do here: "local <id> on|off" shares the folder's local
// titles with it too (off by default); "limits <id> <streams>
// <transcodes> [<downloads> <downloads a day> <download kbps> <scans a
// day>]" sets its streams, and allows downloads and scans (none by
// default). On the other side, "download <id> <key>" prints the URL of
// the file to save (a download lives 24 hours, its late reports 30
// days: "late <download> <position ms>" sends one), and "previews <id>
// <key>" fetches a film's previews before it plays.
// "rotate" moves this server to its next key; "stolen" revokes its key
// and rotates ("stolen none": without the next key, every pairing ends);
// "confirm <id> <fingerprint>" accepts a peer's new key, the one whose fingerprint was compared.
// "address <url>" moves this server (listen there too, so it reaches
// itself); "uncallable on|off" says whether it can be called.
//
// Groups: "group-create <name>" founds one; "groups" lists them, with
// their members, the requests and joins waiting; "invite <group>" makes a
// code for it (redeemed with "redeem", accepted with "accept", or, from a
// peer already, "join-accept <group> <peer>"); "pair <group> <mail>"
// accepts a member's request, "refuse <group> <mail>" refuses it;
// "admin <group> <member>" names a member admin (the owner only), "ban
// <group> <member>" bans one; "dissolve <group>" ends the group and the
// pairings only it made;
// "group-offer <group>" shares the folder with the group; "group-local
// <group> on|off" its local titles too; "auto <group> on|off" accepts its
// members by itself; "leave <group>" leaves it.
//
// Relations (core section 7.7): "individual <id>" asks a peer linked
// through a group for the individual relation, or accepts its ask;
// "end-individual <id>" ends it (the link stays while a group holds it);
// "block <id>" ends the link and keeps the peer away from every group.
package main

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/msfp-io/msfp-go"
	"github.com/msfp-io/msfp-go/store/jsonfile"
	"github.com/msfp-io/msfp-go/wire"
)

func main() {
	address := flag.String("address", "", "this server's address, https://host[:port]")
	listen := flag.String("listen", ":8443", "where to listen")
	data := flag.String("data", "msfp-data", "the directory of its records")
	loopback := flag.Bool("loopback", false, "allow peers on this machine")
	shared := flag.String("folder", "", "the folder of films and series to share")
	flag.Parse()
	ctx := context.Background()

	store, err := jsonfile.Open(*data)
	if err != nil {
		log.Fatal(err)
	}
	cert := selfSigned(*address)
	cfg := msfp.Config{Address: *address, Store: store, AllowLoopback: *loopback,
		Pins: []string{wire.Pin(cert.Leaf)}, Notifier: printer{}, Parts: []string{"catalog", "playback", "media", "video", "groups"}}
	var f *folder
	if *shared != "" {
		f = &folder{dir: *shared}
		cfg.Catalog, cfg.Playback, cfg.Media = f, f, f
	}
	eng, err := msfp.Open(ctx, cfg)
	if err != nil {
		log.Fatal(err)
	}
	if f != nil {
		f.opaque = eng.OpaqueKeyPart
	}
	mux := http.NewServeMux()
	mux.Handle("/api/v1/federation/", eng.FederationHandler())
	mux.Handle("/api/v1/stream/", eng.StreamHandler(nil))
	mux.HandleFunc("/watch/{id}/{rest...}", func(w http.ResponseWriter, r *http.Request) {
		p, ok := msfp.ParseMediaPath(r.PathValue("rest"))
		if !ok {
			http.NotFound(w, r)
			return
		}
		err := eng.Fetch(r.Context(), r.PathValue("id"), p, r.Header.Get("Range"), msfp.NewHTTPSink(r.Context(), w))
		switch {
		case errors.Is(err, msfp.ErrRangeNotSatisfiable):
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		case errors.Is(err, msfp.ErrServerBusy):
			w.WriteHeader(http.StatusServiceUnavailable)
		case err != nil:
			http.NotFound(w, r)
		}
	})
	srv := &http.Server{Addr: *listen, Handler: mux, TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}}}
	go func() { log.Fatal(srv.ListenAndServeTLS("", "")) }()
	go eng.Run(ctx)

	me, _ := eng.Server(ctx)
	fmt.Println("this server:", me.Address, me.Fingerprint)
	in := bufio.NewScanner(os.Stdin)
	for fmt.Print("> "); in.Scan(); fmt.Print("> ") {
		cmd, arg, _ := strings.Cut(strings.TrimSpace(in.Text()), " ")
		switch cmd {
		case "code":
			code, _, err := eng.MakeCode(ctx, arg)
			show(code, err)
		case "redeem":
			p, err := eng.RedeemCode(ctx, arg)
			show(fmt.Sprintf("waiting for %s's operator; its fingerprint: %s", p.Name, p.Fingerprint), err)
		case "accept":
			p, err := eng.Accept(ctx, arg)
			show("paired with "+p.Name, err)
		case "end":
			show("ended", eng.End(ctx, arg))
		case "individual":
			p, err := eng.AskIndividual(ctx, arg)
			show(fmt.Sprintf("individual: %v, asked: %v", p.Individual, p.IndividualAsked), err)
		case "end-individual":
			show("individual relation ended", eng.EndIndividual(ctx, arg))
		case "block":
			show("blocked", eng.BlockPeer(ctx, arg))
		case "rotate":
			show("key changed; peers told", eng.Rotate(ctx, arg))
		case "stolen":
			rotated, err := eng.KeyStolen(ctx, strings.TrimPrefix(arg, "none"), arg == "none")
			show(fmt.Sprintf("key revoked; rotated to the next key: %v", rotated), err)
		case "confirm":
			peer, fingerprint, _ := strings.Cut(arg, " ")
			p, err := eng.ConfirmRotation(ctx, peer, fingerprint)
			show("new key confirmed: "+p.Fingerprint, err)
		case "address":
			show("moving; peers are told once this server answers there", eng.SetAddress(ctx, arg))
		case "uncallable":
			show("can't be called: "+arg, eng.SetUncallable(ctx, arg == "on"))
		case "offer":
			show("offered", eng.SetOffers(ctx, arg, []string{"folder"}))
		case "local":
			peer, on, _ := strings.Cut(arg, " ")
			show("local titles shared: "+on, eng.SetLocal(ctx, peer, on == "on"))
		case "limits":
			peer, rest, _ := strings.Cut(arg, " ")
			var l msfp.Limits
			_, err := fmt.Sscan(rest, &l.Streams, &l.Transcodes, &l.Downloads, &l.DownloadsPerDay, &l.DownloadKbps, &l.ScansPerDay)
			if l.ScansPerDay > 0 {
				l.ScanBytes = wire.RecommendedScanBytes // a scan reads at most 32 MiB: the scan's answer says so
			}
			if err == nil || errors.Is(err, io.EOF) {
				err = eng.SetLimits(ctx, peer, l)
			}
			show(fmt.Sprintf("limits: %+v", l), err)
		case "download":
			peer, key, _ := strings.Cut(arg, " ")
			pb, err := eng.Play(ctx, peer, msfp.PlayRequest{Title: key, Purpose: msfp.PurposeDownload, Delivery: msfp.DeliveryFile})
			show(fmt.Sprintf("%s/watch/%s/file  (%d bytes; stop %s)", *address, pb.ID, pb.Size, pb.ID), err)
		case "late":
			id, pos, _ := strings.Cut(arg, " ")
			var ms int64
			fmt.Sscan(pos, &ms)
			show("sent", eng.ReportOffline(ctx, id, msfp.OfflineReport{PositionMs: ms, At: time.Now()}))
		case "previews":
			peer, key, _ := strings.Cut(arg, " ")
			n, err := previewsOf(ctx, eng, store, peer, key)
			show(fmt.Sprintf("%d sheets fetched", n), err)
		case "want":
			libs, err := eng.TheirLibraries(ctx, arg)
			var ids []string
			for _, l := range libs {
				ids = append(ids, l.ID)
			}
			if err == nil {
				err = eng.SetWants(ctx, arg, ids)
			}
			n, err := readNow(ctx, eng, arg, err)
			show(fmt.Sprintf("%d titles", n), err)
		case "titles":
			err := store.Read(ctx, func(tx msfp.Tx) error {
				titles, err := tx.PeerTitles(arg, "", 1000)
				for _, t := range titles {
					fmt.Println(t.Common().Key)
				}
				return err
			})
			show("", err)
		case "play":
			peer, key, _ := strings.Cut(arg, " ")
			// No delivery: the baseline, H.264 and AAC in HLS, which a
			// browser plays (MSFP Media playing 2.7). A viewer's server
			// that knows its device would choose from the copy's facts.
			pb, err := eng.Play(ctx, peer, msfp.PlayRequest{Title: key})
			if err == nil {
				watches.start(ctx, eng, pb.ID)
			}
			name := map[string]string{"hls": "master.m3u8", "file": "file"}[pb.Protocol]
			show(fmt.Sprintf("%s/watch/%s/%s  (%s, %s; stop %s)", *address, pb.ID, name, pb.Method, pb.Protocol, pb.ID), err)
		case "pause", "resume":
			show(cmd+"d", watches.pause(eng, arg, cmd == "pause"))
		case "stop":
			watches.stop(arg)
			show("stopped", eng.Stop(ctx, arg, -1))
		case "rescan":
			eng.CatalogChanged()
		case "group-create":
			g, err := eng.CreateGroup(ctx, arg, msfp.GroupSettingsDefault)
			show("group "+g.ID, err)
		case "groups":
			groups, err := eng.Groups(ctx)
			for _, g := range groups {
				fmt.Printf("group %s %q %s\n", g.ID, g.Name, g.Role)
				if g.NoWayIn {
					fmt.Println("  no way in: no pairing through this group")
				}
				for _, m := range g.Members {
					fmt.Printf("  member %s %q %s peer=%s\n", m.ID, m.Name, m.Role, m.Peer)
				}
				for _, r := range g.Requests {
					fmt.Printf("  request %s from %q\n", r.Mail, r.Name)
				}
				for _, j := range g.Joins {
					fmt.Printf("  join %s %q\n", j.Peer, j.Name)
				}
			}
			show("", err)
		case "invite":
			code, _, err := eng.MakeCodeWith(ctx, msfp.CodeOptions{Group: arg, Uses: 10})
			show(code, err)
		case "pair", "refuse", "join-accept", "auto", "admin", "ban":
			group, rest, _ := strings.Cut(arg, " ")
			var err error
			switch cmd {
			case "pair":
				err = eng.AcceptRequest(ctx, group, rest)
			case "refuse":
				err = eng.RefuseRequest(ctx, group, rest)
			case "join-accept":
				err = eng.AcceptJoin(ctx, group, rest)
			case "auto":
				err = eng.SetGroupAnswer(ctx, group, rest == "on")
			case "admin":
				err = eng.SetAdmin(ctx, group, rest, true)
			case "ban":
				err = eng.Ban(ctx, group, rest, "")
			}
			show("done", err)
		case "group-offer":
			show("offered", eng.SetGroupOffers(ctx, arg, []string{"folder"}))
		case "group-local":
			group, on, _ := strings.Cut(arg, " ")
			show("local titles shared: "+on, eng.SetGroupLocal(ctx, group, on == "on"))
		case "leave":
			show("left", eng.LeaveGroup(ctx, arg, nil))
		case "dissolve":
			show("dissolved", eng.DissolveGroup(ctx, arg, false))
		case "peers":
			eng.PanelOpen()
			peers, err := eng.Peers(ctx)
			for _, p := range peers {
				fmt.Printf("%s  %-7s %s  %s  %s", p.ID, p.State, p.Fingerprint, p.Name, p.Address)
				switch {
				case p.Individual:
					fmt.Print("  individual")
				case p.IndividualAsked:
					fmt.Print("  asked")
				case p.IndividualAsks:
					fmt.Print("  asks-you")
				}
				if len(p.Groups) > 0 {
					fmt.Printf("  groups=%d", len(p.Groups))
				}
				if p.Pending != nil {
					fmt.Print("  new key to confirm: ", p.Pending.Fingerprint)
				}
				if r := p.Reading; r != nil && r.Failure != "" {
					fmt.Print("  titles not read: ", r.Failure, " ", r.Refusal)
				}
				fmt.Println()
			}
			show("", err)
		default:
			fmt.Println("code [note] | redeem <code> | accept <id> | end <id> | peers | rotate [key] | stolen [key|none] | " +
				"confirm <id> <fingerprint> | address <url> | uncallable on|off | offer <id> | local <id> on|off | limits <id> <n>... | want <id> | titles <id> | " +
				"play <id> <key> | download <id> <key> | late <download> <ms> | previews <id> <key> | stop <playback> | rescan | " +
				"group-create <name> | groups | invite <group> | pair <group> <mail> | refuse <group> <mail> | join-accept <group> <peer> | admin <group> <member> | ban <group> <member> | group-offer <group> | group-local <group> on|off | auto <group> on|off | leave <group> | dissolve <group>")
		}
	}
}

// previewsOf fetches the seek-bar previews of a peer's title's first
// copy, sheet by sheet: someone opened it (MSFP Media video 5.5).
func previewsOf(ctx context.Context, eng *msfp.Engine, store *jsonfile.Store, peer, key string) (int, error) {
	var t msfp.Title
	err := store.Read(ctx, func(tx msfp.Tx) error {
		var err error
		t, err = tx.PeerTitle(peer, key)
		return err
	})
	if err != nil {
		return 0, err
	}
	v, ok := t.(*msfp.VideoTitle)
	if !ok {
		return 0, msfp.ErrNotFound
	}
	c, ok := v.BestCopy()
	if !ok || c.PreviewLayout == nil {
		return 0, msfp.ErrNotFound
	}
	for n := range c.PreviewLayout.SheetCount() {
		if _, err := eng.PreviewSheet(ctx, peer, key, c.ID, n); err != nil {
			return n, err
		}
	}
	return c.PreviewLayout.SheetCount(), nil
}

// readNow reads a peer's titles, unless err.
func readNow(ctx context.Context, eng *msfp.Engine, peer string, err error) (int, error) {
	if err != nil {
		return 0, err
	}
	return eng.ReadNow(ctx, peer)
}

func show(ok string, err error) {
	if err != nil {
		fmt.Println("error:", err)
	} else if ok != "" {
		fmt.Println(ok)
	}
}

// printer prints the engine's events.
type printer struct{}

func (printer) Notify(e msfp.Event) {
	if r, ok := e.(msfp.RemotePlaybackEnded); ok {
		// Ended on the peer's side (or here): no more reports.
		watches.stop(r.Playback)
	}
	if w, ok := e.(msfp.PeerWaiting); ok {
		fmt.Printf("\n%s used your code; its fingerprint is %s. Compare, then: accept %s\n", w.Name, w.Fingerprint, w.Peer)
		return
	}
	fmt.Printf("\n%T %+v\n", e, e)
}

// selfSigned is a certificate for address's host, made at each start:
// its pin is named in this server's hellos, so peers accept it.
func selfSigned(address string) tls.Certificate {
	u, err := url.Parse(address)
	if err != nil {
		log.Fatal(err)
	}
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()),
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(365 * 24 * time.Hour)}
	if ip := net.ParseIP(u.Hostname()); ip != nil {
		tmpl.IPAddresses = []net.IP{ip}
	} else {
		tmpl.DNSNames = []string{u.Hostname()}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, priv)
	if err != nil {
		log.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(der)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: priv, Leaf: leaf}
}

// The playbacks of peers' titles open here, each reported to its peer
// until stopped (MSFP Media playing 3): at once, on a pause or a
// resume, and every minute (the engine sends one report per 45 seconds
// at most). A real host reports what its player says; this example has
// none, so the time played stands for the position.
var watches = &watching{open: map[string]*watch{}}

type watching struct {
	mu   sync.Mutex
	open map[string]*watch
}

type watch struct {
	stop   context.CancelFunc
	posMs  int64
	paused bool
	since  time.Time // when playing last resumed
}

func (ws *watching) start(ctx context.Context, eng *msfp.Engine, id string) {
	ctx, cancel := context.WithCancel(ctx)
	ws.mu.Lock()
	ws.open[id] = &watch{stop: cancel, since: time.Now()}
	ws.mu.Unlock()
	eng.Progress(id, 0, false)
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				pos, paused, ok := ws.where(id)
				if !ok {
					return
				}
				eng.Progress(id, pos, paused)
			}
		}
	}()
}

// where is a playback's position and whether it is paused.
func (ws *watching) where(id string) (int64, bool, bool) {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	w, ok := ws.open[id]
	if !ok {
		return 0, false, false
	}
	if w.paused {
		return w.posMs, true, true
	}
	return w.posMs + time.Since(w.since).Milliseconds(), false, true
}

func (ws *watching) pause(eng *msfp.Engine, id string, paused bool) error {
	pos, was, ok := ws.where(id)
	if !ok {
		return errors.New("no such playback here")
	}
	ws.mu.Lock()
	if w := ws.open[id]; w != nil && was != paused {
		w.posMs, w.paused, w.since = pos, paused, time.Now()
	}
	ws.mu.Unlock()
	eng.Progress(id, pos, paused)
	return nil
}

func (ws *watching) stop(id string) {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	if w, ok := ws.open[id]; ok {
		w.stop()
		delete(ws.open, id)
	}
}
