package marketplace

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	shared "github.com/CharitonMedia/togavsu/internal/marketplace"
)

// ScanJob is durable. Report rescans share the single scan worker with uploads.
type ScanJob struct {
	Verification bool      `json:"verification,omitempty"`
	Failures     int       `json:"failures,omitempty"`
	NextAttempt  time.Time `json:"next_attempt,omitempty"`
	ID           string    `json:"id"`
	ModuleID     string    `json:"module_id"`
	Version      string    `json:"version"`
	Rescan       bool      `json:"rescan"`
	Report       bool      `json:"report"`
}

func enqueueScan(st *State, id, version string, rescan, report bool, now time.Time) {
	for i := range st.ScanQueue {
		j := &st.ScanQueue[i]
		if j.ModuleID == id && j.Version == version {
			j.Report = j.Report || report
			return
		}
	}
	st.ScanQueue = append(st.ScanQueue, ScanJob{ID: hashToken(fmt.Sprint(now, id, version, len(st.ScanQueue))), ModuleID: id, Version: version, Rescan: rescan, Report: report})
}

// ScanResult mirrors the scanner's HTTP contract. The marketplace imports no scanner code.
type ScanResult struct {
	Engine struct {
		ClamAVDB string `json:"clamav_db"`
	} `json:"engine"`
	Verdict string `json:"verdict"`
	Error   string `json:"error"`
	Malware []struct {
		Where     string `json:"where"`
		Path      string `json:"path"`
		Signature string `json:"signature"`
	} `json:"malware"`
	Encrypted []struct {
		Where     string `json:"where"`
		Path      string `json:"path"`
		Signature string `json:"signature"`
	} `json:"encrypted"`
	Vulnerabilities []struct {
		Where     string `json:"where"`
		ID        string `json:"id"`
		Severity  string `json:"severity"`
		Package   string `json:"package"`
		Installed string `json:"installed"`
		Fixed     string `json:"fixed"`
	} `json:"vulnerabilities"`
	Secrets []struct {
		Where string `json:"where"`
		Path  string `json:"path"`
		Rule  string `json:"rule"`
	} `json:"secrets"`
	Image struct {
		Available     bool     `json:"available"`
		DigestMatches bool     `json:"digest_matches"`
		User          string   `json:"user"`
		ExposedPorts  []string `json:"exposed_ports"`
		Platforms     []string `json:"platforms"`
	} `json:"image"`
}

func (m *Market) SetHTTPClient(client *http.Client) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.httpClient = client
}
func (m *Market) client() *http.Client {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.httpClient != nil {
		return m.httpClient
	}
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}
func readSecret(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}
func (m *Market) scan(ctx context.Context, cfg Config, v Version) (ScanResult, error) {
	var result ScanResult
	body, err := m.store.getPackage(v.Digest)
	if err != nil {
		return result, err
	}
	if shared.Digest(body) != v.Digest {
		return result, errors.New("stored package digest mismatch")
	}
	var container struct {
		Image  string `json:"image"`
		Digest string `json:"digest"`
	}
	raw, err := json.Marshal(v.Manifest["container"])
	if err != nil {
		return result, err
	}
	if err = json.Unmarshal(raw, &container); err != nil {
		return result, err
	}
	token, err := readSecret(cfg.ScannerTokenFile)
	if err != nil {
		return result, err
	}
	if len(token) < 32 {
		return result, errors.New("scanner token must be at least 32 bytes")
	}
	raw, err = json.Marshal(map[string]string{"package_base64": base64.StdEncoding.EncodeToString(body), "image": container.Image, "digest": container.Digest})
	if err != nil {
		return result, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(cfg.ScannerURL, "/")+"/v1/scan", bytes.NewReader(raw))
	if err != nil {
		return result, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	res, err := m.client().Do(req)
	if err != nil {
		return result, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return result, fmt.Errorf("scanner HTTP %d", res.StatusCode)
	}
	if err = json.NewDecoder(io.LimitReader(res.Body, shared.MaxPackageBytes())).Decode(&result); err != nil {
		return result, err
	}
	if len(result.Malware) == 0 && (result.Verdict == "error" || (result.Verdict != "clean" && result.Verdict != "malware")) {
		return result, errors.New("scanner could not complete the scan")
	}
	return result, nil
}

func scanFindings(cfg Config, v Version, result ScanResult) (malware, reject, flag, hardReject []string) {
	if result.Verdict == "malware" {
		malware = append(malware, "The scanner found malware.")
	}
	for _, x := range result.Malware {
		malware = append(malware, fmt.Sprintf("Malware in %s: %s (%s)", x.Where, x.Path, x.Signature))
	}
	for _, x := range result.Encrypted {
		flag = append(flag, fmt.Sprintf("The scanner found an encrypted archive in %s: %s (%s)", x.Where, x.Path, x.Signature))
	}
	for _, x := range result.Vulnerabilities {
		reason := fmt.Sprintf("%s %s in %s; installed %s; fixed %s", x.Severity, x.ID, x.Package, x.Installed, x.Fixed)
		if x.Where != "" {
			reason += " (" + x.Where + ")"
		}
		if slices.Contains(cfg.RejectSeverities, strings.ToUpper(x.Severity)) {
			reject = append(reject, reason)
		} else if slices.Contains(cfg.FlagSeverities, strings.ToUpper(x.Severity)) {
			flag = append(flag, reason)
		}
	}
	if cfg.RejectSecrets {
		for _, x := range result.Secrets {
			hardReject = append(hardReject, fmt.Sprintf("Secret finding in %s: %s (%s)", x.Where, x.Path, x.Rule))
		}
	}
	if !result.Image.Available {
		hardReject = append(hardReject, "The image is unavailable.")
	}
	if result.Image.Available && !result.Image.DigestMatches {
		hardReject = append(hardReject, "The image digest does not match.")
	}
	var container struct {
		Port int `json:"port"`
	}
	raw, _ := json.Marshal(v.Manifest["container"])
	_ = json.Unmarshal(raw, &container)
	for _, port := range result.Image.ExposedPorts {
		n, err := strconv.Atoi(strings.Split(port, "/")[0])
		if err != nil || n != container.Port {
			hardReject = append(hardReject, "The image exposes a port other than container.port: "+port)
		}
	}
	return
}

// ScanTick scans one job. Failures stay queued and rotate so one outage cannot starve others.
func (m *Market) ScanTick(ctx context.Context) error {
	m.scanMu.Lock()
	defer m.scanMu.Unlock()
	var job ScanJob
	var v Version
	var cfg Config
	m.read(func(st *State) {
		cfg = m.cfg
		if len(st.ScanQueue) == 0 {
			return
		}
		for _, candidate := range st.ScanQueue {
			if m.now().Before(candidate.NextAttempt) {
				continue
			}
			held := false
			for _, l := range st.Listings {
				if l.ID != candidate.ModuleID {
					continue
				}
				for _, x := range l.Versions {
					if x.Version != candidate.Version {
						continue
					}
					a := findAuthor(st, l.AuthorID)
					if !candidate.Verification && x.ScanStatus == "pending" && (l.Pulled || (a != nil && a.Banned)) {
						// Keep pending uploads queued without blocking other
						// listings or malware verification behind them.
						held = true
					} else if !l.Pulled || l.MalwarePending {
						v = x
					}
				}
			}
			if !held {
				job = candidate
				break
			}
		}
	})
	if job.ID == "" {
		return nil
	}
	if v.Version == "" {
		return m.commit(func(st *State) error {
			st.ScanQueue = slices.DeleteFunc(st.ScanQueue, func(j ScanJob) bool { return j.ID == job.ID })
			return nil
		})
	}
	var result ScanResult
	var scanErr error
	waiting := false
	if job.Verification {
		var hit MalwareHit
		m.read(func(st *State) {
			for _, l := range st.Listings {
				if l.ID == job.ModuleID {
					if h := pendingMalwareHit(&l, v); h != nil {
						hit = *h
					}
				}
			}
		})
		if hit.Version == "" {
			scanErr = errors.New("verification artifact does not match the malware hit")
		} else {
			var database string
			database, scanErr = m.scannerDatabase(ctx, cfg)
			if scanErr == nil {
				waiting, scanErr = waitingForDatabase(hit.Database, database)
			}
			if scanErr == nil && !waiting {
				result, scanErr = m.scan(ctx, cfg, v)
				if scanErr == nil {
					// The database may have changed between the metadata request and scan.
					waiting, scanErr = waitingForDatabase(hit.Database, result.Engine.ClamAVDB)
					if (result.Verdict != "clean" && result.Verdict != "malware") || !result.Image.Available || !result.Image.DigestMatches {
						scanErr = errors.New("scanner could not complete the verification scan")
					}
				}
			}
		}
	} else {
		result, scanErr = m.scan(ctx, cfg, v)
	}
	// Registry failures can return a successful verdict after scanning only the
	// package. That cannot clear a malware hit or complete a listed-version rescan.
	// An initial malware finding still pulls immediately, even on a partial scan.
	incompleteImage := !result.Image.Available || !result.Image.DigestMatches
	if scanErr == nil && !waiting && (job.Verification || job.Rescan || job.Report) && incompleteImage &&
		(job.Verification || (len(result.Malware) == 0 && result.Verdict != "malware")) {
		scanErr = errors.New("scanner could not complete the image scan")
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	err := m.commit(func(st *State) error {
		pos := -1
		for i, j := range st.ScanQueue {
			if j.ID == job.ID {
				pos = i
				job = j
				break
			}
		}
		if pos < 0 {
			return nil
		}
		for i := range st.Listings {
			l := &st.Listings[i]
			if l.ID != job.ModuleID {
				continue
			}
			// The scan ran without the state lock. A pull or ban since selection
			// takes precedence over ordinary results. Verification may finish its
			// evidence cycle while pulled, but cannot lift an independent pull/ban.
			a := findAuthor(st, l.AuthorID)
			if !job.Verification && (l.Pulled || (a != nil && a.Banned)) {
				// A pending upload still needs a fresh scan after restore.
				// Completed versions keep the existing rescan behavior.
				if v.ScanStatus != "pending" {
					st.ScanQueue = slices.Delete(st.ScanQueue, pos, pos+1)
				}
				return nil
			}
			for j := range l.Versions {
				x := &l.Versions[j]
				if x.Version != job.Version {
					continue
				}
				if waiting && scanErr == nil {
					retry := st.ScanQueue[pos]
					// The marketplace has no scanner refresh-interval setting;
					// poll with the existing retry delay without counting a failure.
					retry.NextAttempt = m.now().Add(scanBackoff(retry.Failures))
					st.ScanQueue = append(slices.Delete(st.ScanQueue, pos, pos+1), retry)
					return nil
				}
				if scanErr != nil {
					x.ScanErrors++
					st.ScanQueue[pos].Failures++
					st.ScanQueue[pos].NextAttempt = m.now().Add(scanBackoff(st.ScanQueue[pos].Failures))
					if job.Report {
						if st.ScanQueue[pos].Failures >= 3 && !l.ReportScanErrorNotified {
							l.ReportScanErrorNotified = true
							m.queueMail(st, m.cfg.OperatorEmail, "Marketplace reported listing still hidden: scan cannot run", fmt.Sprintf("Module %s version %s is still hidden because its report rescan cannot run after three failed attempts. Retries continue with backoff.", l.ID, x.Version))
						}
					} else if x.ScanErrors >= 3 && !x.ScanErrorNotified {
						x.ScanErrorNotified = true
						if job.Rescan && visible(*x) {
							reasons := []string{"Could not be rescanned"}
							if result.Verdict == "clean" && !result.Image.Available {
								reasons = append(reasons, "The module's image is no longer available from its registry")
							}
							m.flagScan(st, l, x, reasons, true)
						} else {
							m.queueMail(st, m.cfg.OperatorEmail, "Marketplace scanner needs attention", fmt.Sprintf("Module %s version %s has failed scanning three times.", l.ID, x.Version))
						}
					}
					retry := st.ScanQueue[pos]
					st.ScanQueue = append(slices.Delete(st.ScanQueue, pos, pos+1), retry)
					return nil
				}
				if job.Verification {
					hit := pendingMalwareHit(l, *x)
					if hit == nil {
						return errors.New("verification artifact changed")
					}
					m.finishMalwareVerification(st, l, x, hit, result)
					st.ScanQueue = slices.Delete(st.ScanQueue, pos, pos+1)
					queueMalwareVerification(st, l, m.now())
					if !l.Pulled && len(l.ReportScanVersions) > 0 {
						m.finishReportScan(st, l)
					}
					return nil
				}
				before := *x
				x.ScanErrors = 0
				x.ScanErrorNotified = false
				x.LastScanned = m.now()
				oldIDs := previousScanRiskIDs(*x)
				if job.Report {
					// A report queued by an older release has only its status baseline.
					// Save its findings before this scan replaces them, just as Report does.
					if l.ReportScanFindingIDs == nil {
						l.ReportScanFindingIDs = map[string][]string{}
					}
					if _, ok := l.ReportScanFindingIDs[x.Version]; !ok {
						l.ReportScanFindingIDs[x.Version] = slices.Clone(oldIDs)
					}
				}
				x.ScanReasons = nil
				x.ScanFindingIDs = scanRiskIDs(m.cfg, *x, result)
				malware, reject, flag, hardReject := scanFindings(m.cfg, *x, result)
				// Rescans flag newly found vulnerability/secret risks rather than silently removing a running version.
				if len(malware) > 0 {
					m.recordMalwareHit(st, l, x, before, result, malware)
				} else if len(reject) > 0 || len(flag) > 0 || len(hardReject) > 0 {
					reasons := append(append(hardReject, reject...), flag...)
					x.ScanReasons = reasons
					if !job.Rescan && (len(hardReject) > 0 || len(reject) > 0) {
						x.ScanStatus = "rejected"
						if a := findAuthor(st, l.AuthorID); a != nil {
							m.queueMail(st, a.Email, "Marketplace scan results", l.ID+" "+x.Version+"\n"+strings.Join(reasons, "\n"))
						}
					} else {
						if job.Rescan && !result.Image.Available {
							for k, reason := range reasons {
								if reason == "The image is unavailable." {
									reasons[k] = "The module's image is no longer available from its registry"
								}
							}
						}
						worse := !x.Flagged || worseScanRiskIDs(oldIDs, x.ScanFindingIDs)
						m.flagScan(st, l, x, reasons, worse)
					}

				} else {
					x.ScanStatus = "passed"
					if job.Rescan && before.ScanStatus == "flagged" {
						x.Flagged = false
						x.FlagNote = ""
					}
				}
				var worseReportVersions []string
				if job.Report && !l.Pulled {
					worseReportVersions = reportWorseVersions(l)
					if len(worseReportVersions) > 0 {
						m.reportScanWorsened(st, l)
					} else {
						l.ReportScanWorse = false
					}
				}
				st.ScanQueue = slices.Delete(st.ScanQueue, pos, pos+1)
				if slices.Contains(worseReportVersions, x.Version) {
					m.queueReportRescan(st, l.ID, x.Version, m.now())
				}
				queueMalwareVerification(st, l, m.now())
				// An upload only clears its own scan gate, never a report hold.
				// Published versions are immutable: authors cannot delete/yank
				// them. Removing a registry image leaves an incomplete report
				// rescan, which must keep the hold and its original baselines.
				if job.Report && l.Hidden && !l.Pulled {
					m.finishReportScan(st, l)
				}
				return nil
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return scanErr
}

func (m *Market) finishReportScan(st *State, l *ListingRecord) {
	for _, j := range st.ScanQueue {
		if j.ModuleID == l.ID && j.Report {
			return
		}
	}
	worse := reportWorseVersions(l)
	if len(worse) > 0 {
		// Keep the pre-report baseline until a rescan clears the hold. A
		// successful but worse scan retries on the normal rescan cadence;
		// scanner errors continue to use the worker's existing backoff.
		now := m.now()
		for _, version := range worse {
			m.queueReportRescan(st, l.ID, version, now)
		}
		m.reportScanWorsened(st, l)
		return
	}
	for i := range l.Versions {
		v := &l.Versions[i]
		if slices.Contains(l.ReportScanVersions, v.Version) {
			v.ReportCleanAt = m.now()
			v.ReportCleanImageDigest = imageDigest(*v)
			v.ReportRepeatNotified = false
		}
	}
	closeReportHold(st, l)
	m.queueMail(st, m.cfg.OperatorEmail, "Marketplace rescan clean; listing restored", l.ID+": rescan clean; listing restored")
}

func reportWorseVersions(l *ListingRecord) []string {
	worse := []string{}
	for _, v := range l.Versions {
		if slices.Contains(l.ReportScanVersions, v.Version) &&
			(scanRank(v.ScanStatus) > scanRank(l.ReportScanBefore[v.Version]) ||
				worseScanRiskIDs(l.ReportScanFindingIDs[v.Version], previousScanRiskIDs(v))) {
			worse = append(worse, v.Version)
		}
	}
	return worse
}

func (m *Market) queueReportRescan(st *State, id, version string, now time.Time) {
	enqueueScan(st, id, version, true, true, now)
	for i := range st.ScanQueue {
		job := &st.ScanQueue[i]
		if job.ModuleID == id && job.Version == version {
			job.NextAttempt = now.Add(dur("h", m.cfg.RescanHours))
		}
	}
}

// Persist the first worse result immediately, even while other versions await scans.
func (m *Market) reportScanWorsened(st *State, l *ListingRecord) {
	if !l.ReportScanWorse {
		m.queueMail(st, m.cfg.OperatorEmail, "Marketplace listing stays hidden", l.ID+": the automatic rescan returned a worse result. The listing stays hidden until an automatic rescan clears it; rescans continue automatically.")
	}
	l.ReportScanWorse = true
}

func closeReportHold(st *State, l *ListingRecord) {
	l.Hidden = false
	l.ReportScanWorse = false
	l.ReportScanVersions = nil
	l.ReportScanBefore = nil
	l.ReportScanFindingIDs = nil
	l.ReportScanErrorNotified = false
	for i := range st.ScanQueue {
		if st.ScanQueue[i].ModuleID == l.ID {
			st.ScanQueue[i].Report = false
		}
	}
	for i := range st.Reports {
		if st.Reports[i].ModuleID == l.ID {
			st.Reports[i].Closed = true
		}
	}
}

// RescanTick queues listed versions when due. Legacy versions have no last scan and run on the first pass.
func (m *Market) RescanTick() error {
	now := m.now()
	due := false
	m.read(func(st *State) {
		for _, l := range st.Listings {
			if malwareVerificationDue(st, l) {
				due = true
				return
			}
			if l.Pulled {
				continue
			}
			for _, v := range l.Versions {
				if !visible(v) || (!v.LastScanned.IsZero() && now.Before(v.LastScanned.Add(dur("h", m.cfg.RescanHours)))) {
					continue
				}
				queued := false
				for _, job := range st.ScanQueue {
					if job.ModuleID == l.ID && job.Version == v.Version {
						queued = true
						break
					}
				}
				if !queued {
					due = true
					return
				}
			}
		}
	})
	if !due {
		return nil
	}
	return m.commit(func(st *State) error {
		for i := range st.Listings {
			l := &st.Listings[i]
			queueMalwareVerification(st, l, now)
			if l.Pulled {
				continue
			}
			for _, v := range l.Versions {
				if visible(v) && (v.LastScanned.IsZero() || !now.Before(v.LastScanned.Add(dur("h", m.cfg.RescanHours)))) {
					enqueueScan(st, l.ID, v.Version, true, l.Hidden && slices.Contains(l.ReportScanVersions, v.Version), now)
				}
			}
		}
		return nil
	})
}

// Start launches independent loops. Tests call the ticks directly with their injected clock.
func (m *Market) Start(ctx context.Context) {
	m.startOnce.Do(func() {
		run := func(tick func() error) {
			go func() {
				ticker := time.NewTicker(time.Second)
				defer ticker.Stop()
				for {
					if ctx.Err() != nil {
						return
					}
					if err := tick(); err != nil && ctx.Err() == nil {
						log.Printf("marketplace background work: %v", err)
					}
					select {
					case <-ctx.Done():
						return
					case <-ticker.C:
					}
				}
			}()
		}
		run(func() error { return m.ScanTick(ctx) })
		run(m.RescanTick)
		run(func() error { return m.MailTick(ctx) })
	})
}

func scanRank(status string) int {
	switch status {
	case "flagged":
		return 1
	case "rejected", "pending":
		return 2
	}
	return 0
}

// Only new risk IDs trigger another alert. Detail changes and removed findings do not.
func scanRiskIDs(cfg Config, version Version, result ScanResult) []string {
	ids := []string{}
	for _, v := range result.Vulnerabilities {
		sev := strings.ToUpper(v.Severity)
		if slices.Contains(cfg.FlagSeverities, sev) || slices.Contains(cfg.RejectSeverities, sev) {
			ids = append(ids, "vulnerability:"+sev+":"+v.ID)
		}
	}
	if cfg.RejectSecrets {
		for _, v := range result.Secrets {
			ids = append(ids, "secret:"+v.Rule+":"+v.Path)
		}
	}
	for _, v := range result.Encrypted {
		ids = append(ids, "encrypted:"+v.Signature+":"+v.Path)
	}
	if !result.Image.Available {
		ids = append(ids, "image:unavailable")
	} else if !result.Image.DigestMatches {
		ids = append(ids, "image:digest")
	}
	var container struct {
		Port int `json:"port"`
	}
	raw, _ := json.Marshal(version.Manifest["container"])
	_ = json.Unmarshal(raw, &container)
	for _, port := range result.Image.ExposedPorts {
		n, err := strconv.Atoi(strings.Split(port, "/")[0])
		if err != nil || n != container.Port {
			ids = append(ids, "port:"+port)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}
func (m *Market) flagScan(st *State, l *ListingRecord, v *Version, reasons []string, notify bool) {
	v.ScanStatus = "flagged"
	v.Flagged = true
	v.ScanReasons = reasons
	v.FlagNote = strings.Join(reasons, "\n")
	if !notify {
		return
	}
	addAlert(st, l.ID, v.Version, shared.KindFlag, v.FlagNote, m.now())
	m.queueMail(st, m.cfg.OperatorEmail, "Marketplace scan flagged a version", l.ID+" "+v.Version+"\n"+v.FlagNote)
	if a := findAuthor(st, l.AuthorID); a != nil {
		m.queueMail(st, a.Email, "Marketplace scan results", l.ID+" "+v.Version+"\n"+v.FlagNote)
	}
}

// Older state recorded vulnerability IDs in scan reasons rather than a separate set.
func previousScanRiskIDs(v Version) []string {
	if v.ScanFindingIDs != nil {
		return v.ScanFindingIDs
	}
	ids := []string{}
	for _, reason := range v.ScanReasons {
		fields := strings.Fields(reason)
		if len(fields) > 2 && severityRank(fields[0]) > 0 && fields[2] == "in" {
			ids = append(ids, "vulnerability:"+fields[0]+":"+fields[1])
		}
	}
	return ids
}
func severityRank(severity string) int {
	switch severity {
	case "CRITICAL":
		return 5
	case "HIGH":
		return 4
	case "MEDIUM":
		return 3
	case "LOW":
		return 2
	case "UNKNOWN":
		return 1
	}
	return 0
}
func worseScanRiskIDs(before, after []string) bool {
	for _, id := range after {
		if slices.Contains(before, id) {
			continue
		}
		parts := strings.SplitN(id, ":", 3)
		improved := false
		if len(parts) == 3 && parts[0] == "vulnerability" {
			for _, old := range before {
				previous := strings.SplitN(old, ":", 3)
				if len(previous) == 3 && previous[0] == parts[0] && previous[2] == parts[2] && severityRank(previous[1]) >= severityRank(parts[1]) {
					improved = true
					break
				}
			}
		}
		if !improved {
			return true
		}
	}
	return false
}

// All scan failures retry indefinitely, doubling the delay up to one hour.
func scanBackoff(failures int) time.Duration {
	delay := time.Minute
	for i := 1; i < failures && delay < time.Hour; i++ {
		delay *= 2
	}
	if delay > time.Hour {
		return time.Hour
	}
	return delay
}

func imageDigest(v Version) string {
	raw, _ := json.Marshal(v.Manifest["container"])
	var c struct {
		Digest string `json:"digest"`
	}
	_ = json.Unmarshal(raw, &c)
	return c.Digest
}
