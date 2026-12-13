package marketplace

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	shared "github.com/CharitonMedia/togavsu/internal/marketplace"
)

func assertPulledPackage(t *testing.T, e *env, id string) {
	t.Helper()
	if _, err := e.m.Package(id, "1.0.0"); err != ErrPulled {
		t.Fatal("package allowed", id, err)
	}
	expectCode(t, e.do("GET", "/v1/listings/"+id+"/versions/1.0.0/package", "", nil), 410, "yanked")
}

func TestMKT12OperatorPullDuringPendingRecheck(t *testing.T) {
	for _, note := range []string{"operator hold", "", malwarePendingNote} {
		t.Run(note, func(t *testing.T) {
			e := quarantinedUpload(t)
			if _, err := e.m.Pull("infected", note); err != nil {
				t.Fatal(err)
			}
			before := snapshot(e)
			if _, err := e.m.Pull("infected", "repeated pull"); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before, snapshot(e)) {
				t.Fatal("repeated operator pull changed state")
			}
			if err := e.m.Restore("infected"); err == nil {
				t.Fatal("pending hold restored")
			}
			e.open()
			recheckScanner(t, e, "27801/new", withDatabase(t, cleanScan, "27801/new"))
			scanOne(t, e)
			e.open()
			l := snapshot(e).Listings[0]
			if !l.Pulled || l.MalwarePending || l.PullNote != note || !l.MalwareHits[0].Cleared {
				t.Fatal("clean recheck lost operator pull", l)
			}
			for _, a := range snapshot(e).Alerts {
				if a.Kind == shared.KindRestore {
					t.Fatal("false restore alert")
				}
			}
			assertPulledPackage(t, e, l.ID)
			if err := e.m.Restore(l.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := e.m.Package(l.ID, "1.0.0"); err != nil {
				t.Fatal("normal restore failed", err)
			}
		})
	}
}

// Barriers prove the operator mutation commits after scanner entry and before
// the scanner result is applied; no timing assumptions are needed.
func TestMKT12ScanCommitHonorsConcurrentPullAndBan(t *testing.T) {
	for _, action := range []string{"pull", "manual ban", "verified ban"} {
		for _, reply := range []string{malwareScan, cleanScan} {
			t.Run(action+"/"+reply, func(t *testing.T) {
				e := newEnv(t)
				a := e.author("Author", "author@example.test")
				for _, id := range []string{"scanning", "other"} {
					expectCode(t, e.publish(a, pkg(t, id, "1.0.0"), nil), 202, "")
				}
				if err := e.m.commit(func(st *State) error { enqueueScan(st, "scanning", "1.0.0", true, false, e.now); return nil }); err != nil {
					t.Fatal(err)
				}
				entered, release := make(chan struct{}), make(chan struct{})
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { close(entered); <-release; io.WriteString(w, reply) }))
				t.Cleanup(srv.Close)
				configure(t, e, func(c *Config) { c.ScannerURL = srv.URL })
				done := make(chan error, 1)
				go func() { done <- e.m.ScanTick(context.Background()) }()
				<-entered
				var err error
				if action == "pull" {
					_, err = e.m.Pull("scanning", "operator hold")
				} else {
					err = e.m.commit(func(st *State) error {
						malwareListing := ""
						if action == "verified ban" {
							malwareListing = "other"
						}
						e.m.ban(st, st.Authors[0].ID, malwareListing, "1.0.0", "ban hold")
						return nil
					})
				}
				held := snapshot(e)
				close(release)
				scanErr := <-done
				if err != nil || scanErr != nil {
					t.Fatal(err, scanErr)
				}
				st := snapshot(e)
				if !reflect.DeepEqual(held.Listings, st.Listings) || !reflect.DeepEqual(held.Authors, st.Authors) || len(st.ScanQueue) != 0 {
					t.Fatal("stale result changed held listing or ban", st)
				}
				// A subsequent clean pass cannot undo the pull either.
				if err := e.m.commit(func(st *State) error { enqueueScan(st, "scanning", "1.0.0", true, false, e.now); return nil }); err != nil {
					t.Fatal(err)
				}
				scannerFake(t, e, cleanScan)
				scanOne(t, e)
				e.open()
				for _, l := range snapshot(e).Listings {
					if action == "pull" && l.ID == "other" {
						continue
					}
					if !l.Pulled {
						t.Fatal("held listing relisted", l)
					}
					assertPulledPackage(t, e, l.ID)
				}
			})
		}
	}
}

func TestMKT12CleanRecheckRestoresFullPriorPullState(t *testing.T) {
	for _, kind := range []string{"live", "operator", "manual ban", "verified malware"} {
		t.Run(kind, func(t *testing.T) {
			e := newEnv(t)
			a := e.author("Author", "author@example.test")
			expectCode(t, e.publish(a, pkg(t, "prior-pull", "1.0.0"), nil), 202, "")
			if err := e.m.commit(func(st *State) error {
				l := &st.Listings[0]
				l.Pulled = kind != "live"
				if l.Pulled {
					l.PullNote = kind
				}
				l.VerifiedMalwarePull = kind == "verified malware"
				v := &l.Versions[0]
				var result ScanResult
				// Exercise the hit's snapshot even when an independent pull already exists.
				result.Engine.ClamAVDB = "27800/old"
				e.m.recordMalwareHit(st, l, v, *v, result, []string{"synthetic malware"})
				queueMalwareVerification(st, l, e.now)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			e.open()
			recheckScanner(t, e, "27801/new", withDatabase(t, cleanScan, "27801/new"))
			scanOne(t, e)
			e.open()
			l := snapshot(e).Listings[0]
			if l.Pulled != (kind != "live") || l.MalwarePending || !l.MalwareHits[0].Cleared {
				t.Fatal("wrong prior state", l)
			}
			if kind == "live" {
				if _, err := e.m.Package(l.ID, "1.0.0"); err != nil {
					t.Fatal(err)
				}
			} else {
				assertPulledPackage(t, e, l.ID)
			}
			if kind != "live" {
				if l.PullNote != kind {
					t.Fatal("prior note lost", l)
				}
			}
		})
	}
}

func TestMKT12BannedAuthorPackageRefusedEvenWithoutPull(t *testing.T) {
	e := newEnv(t)
	a := e.author("Author", "author@example.test")
	expectCode(t, e.publish(a, pkg(t, "banned", "1.0.0"), nil), 202, "")
	if err := e.m.commit(func(st *State) error { st.Authors[0].Banned = true; return nil }); err != nil {
		t.Fatal(err)
	}
	e.open()
	assertPulledPackage(t, e, "banned")
}

func TestMKT12VerificationCommitHonorsConcurrentBan(t *testing.T) {
	for _, kind := range []string{"manual", "verified malware"} {
		t.Run(kind, func(t *testing.T) {
			e := newEnv(t)
			a := e.author("Author", "author@example.test")
			for _, id := range []string{"infected", "other"} {
				expectCode(t, e.publish(a, pkg(t, id, "1.0.0"), nil), 202, "")
			}
			if err := e.m.commit(func(st *State) error { enqueueScan(st, "infected", "1.0.0", true, false, e.now); return nil }); err != nil {
				t.Fatal(err)
			}
			scannerFake(t, e, malwareScan)
			scanOne(t, e)
			entered, release := make(chan struct{}), make(chan struct{})
			reply := withDatabase(t, cleanScan, "27801/new")
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/database" {
					writeJSON(w, 200, map[string]string{"clamav_db": "27801/new"})
					return
				}
				close(entered)
				<-release
				io.WriteString(w, reply)
			}))
			t.Cleanup(srv.Close)
			configure(t, e, func(c *Config) { c.ScannerURL = srv.URL })
			done := make(chan error, 1)
			go func() { done <- e.m.ScanTick(context.Background()) }()
			<-entered
			err := e.m.commit(func(st *State) error {
				listing := ""
				if kind == "verified malware" {
					listing = "other"
				}
				e.m.ban(st, st.Authors[0].ID, listing, "1.0.0", "independent ban")
				return nil
			})
			close(release)
			scanErr := <-done
			if err != nil || scanErr != nil {
				t.Fatal(err, scanErr)
			}
			e.open()
			st := snapshot(e)
			if !st.Authors[0].Banned || !st.Keys[0].Revoked || st.Listings[0].MalwarePending || !st.Listings[0].MalwareHits[0].Cleared {
				t.Fatal("verification changed ban or failed to clear hit", st)
			}
			for _, l := range st.Listings {
				if !l.Pulled || l.PullNote != "independent ban" {
					t.Fatal("clean recheck lifted ban", l)
				}
				assertPulledPackage(t, e, l.ID)
			}
			for _, alert := range st.Alerts {
				if alert.Kind == shared.KindRestore {
					t.Fatal("false clearance alert during ban")
				}
			}
			if err := e.m.Unban(st.Authors[0].ID); err != nil {
				t.Fatal(err)
			}
			e.open()
			for _, l := range snapshot(e).Listings {
				assertPulledPackage(t, e, l.ID)
				err := e.m.Restore(l.ID)
				if (kind == "manual") != (err == nil) {
					t.Fatal("wrong restore rule", kind, err)
				}
			}
		})
	}
}

func TestMKT12LegacyPendingPullNeverAssumedLive(t *testing.T) {
	e := quarantinedUpload(t)
	if err := e.m.commit(func(st *State) error {
		// Old state never stored the pre-hit pulled bit, including for empty notes.
		st.Listings[0].BeforeMalwarePull = nil
		st.Listings[0].BeforeMalwarePullNote = ""
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	e.open()
	recheckScanner(t, e, "27801/new", withDatabase(t, cleanScan, "27801/new"))
	scanOne(t, e)
	if l := snapshot(e).Listings[0]; !l.Pulled || l.MalwarePending || !l.MalwareHits[0].Cleared {
		t.Fatal("legacy unknown pull assumed live", l)
	}
	assertPulledPackage(t, e, "infected")
	if err := e.m.Restore("infected"); err != nil {
		t.Fatal("legacy independent pull cannot be restored", err)
	}
}
