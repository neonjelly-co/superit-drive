//go:build memory

package memory

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/neonjelly-co/superit-drive/internal/drawings"
)

// Everything at its most, together, in the same 64 MiB container: as many drawings open as the Drive takes
// (drawings.DefaultLimits), with as much in them as it takes and as many people, and as many outsiders in Superit
// Office as may be (office_test.go), while 40 downloads and 10 uploads of 256 MiB run. Everybody points around, a third of them change a shape several times a second, one in eight
// is on a slow line, and images are put in. The Drive must not be killed, nobody may be cut off, every file moved
// arrives whole, and every drawing is saved with everyone's last change in it.
//
// To see what other limits need, change them, and run it with DRIVE_TEST_MEMORY (such as 96m) for the container and
// GOMEMLIMIT for the Drive in it.
const (
	changeEvery = 200 * time.Millisecond
	pointEvery  = 100 * time.Millisecond
	slowLine    = 30 << 10  // bytes a second
	imageSize   = 6_000_000 // in the file, below drawings.DefaultLimits.Image
	images      = 8         // one in each of as many drawings
	shapeSize   = 2000      // of the shapes that are changed, about a freehand line
)

func TestDrawingsOfficeAndTransfersStayWithin64MiB(t *testing.T) {
	lim := drawings.DefaultLimits
	limit := cmp.Or(os.Getenv("DRIVE_TEST_MEMORY"), limit)
	root := repoRoot(t)
	run(t, "docker", "build", "-q", "-t", driveImage, root)
	run(t, "docker", "build", "-q", "-t", storageImage, filepath.Join(root, "test", "webdav"))
	network := "superit-drive-drawings-" + randomHex(4)
	run(t, "docker", "network", "create", network)
	t.Cleanup(func() { _ = exec.Command("docker", "network", "rm", network).Run() })
	storageID := run(t, "docker", "run", "-d", "--rm", "--label", "superit-drive-test=1", "--network", network,
		"--network-alias", "storage", "-p", "127.0.0.1::80", storageImage)
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", storageID).Run() })
	storage := &webdav{root: "http://" + port(t, storageID, "80") + storageFolder}
	members := t.TempDir()
	if err := os.WriteFile(filepath.Join(members, "members.json"), memberDirectory("load@example.com"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(members, 0o755)
	secret := randomHex(32)
	office := standInOffice(t)
	driveID := run(t, "docker", append(append([]string{"run", "-d"}, office...), "--label", "superit-drive-test=1", "--network", network,
		"--memory="+limit, "--memory-swap="+limit, "-p", "127.0.0.1::8080", "-v", members+":/members:ro",
		"-e", "DRIVE_STORAGE_URL=http://storage", "-e", "DRIVE_STORAGE_USER="+storageUser,
		"-e", "DRIVE_STORAGE_PASSWORD="+storagePass, "-e", "DRIVE_STORAGE_FOLDER="+storageFolder,
		"-e", "DRIVE_ADDRESS="+driveAddress, "-e", "DRIVE_PROJECT_NAME=Drawings test",
		"-e", "DRIVE_HEADER_SECRET="+secret, "-e", "DRIVE_MEMBERS_FILE=/members/members.json", "-e", "GOMEMLIMIT", driveImage)...)
	t.Cleanup(func() {
		if t.Failed() {
			logs, _ := exec.Command("docker", "logs", "--tail", "60", driveID).CombinedOutput()
			t.Logf("the Drive's log, last lines:\n%s", logs)
		}
		_ = exec.Command("docker", "rm", "-f", driveID).Run()
	})
	drive := &client{base: "http://" + port(t, driveID, "8080"), secret: secret, http: &http.Client{Transport: &http.Transport{
		MaxIdleConnsPerHost: 64, DisableCompression: true, ResponseHeaderTimeout: 15 * time.Minute}}}
	drive.waitUntilUp(t)
	sampler := startSampler(t, driveID)
	time.Sleep(2 * time.Second)
	t.Logf("idle: %s", sampler.latest())
	place := drive.myFiles(t)
	folder := drive.newFolder(t, place, "Big")
	seed := pattern{seed: 1, size: fileSize}
	seedItem := drive.uploadResumable(t, place, folder, "Seed.bin", seed, false)

	// What the drawings hold together is as much as is taken, but for what is drawn into them here: half of it in few
	// large ones, the rest in all others alike.
	budget := lim.AllMemory - int64(lim.People)*3*shapeSize - 512<<10
	large := max(1, int(budget/2/(lim.Memory*9/10)))
	each := (budget - int64(large)*(lim.Memory*9/10)) / int64(lim.Rooms-large)
	sizes := make([]int64, lim.Rooms)
	for i := range sizes {
		sizes[i] = each
		if i < large {
			sizes[i] = lim.Memory * 9 / 10
		}
	}
	items := make([]int64, lim.Rooms)
	for i := range items {
		items[i] = drive.drawing(t, place, fmt.Sprintf("Drawing %d.excalidraw", i), sizes[i])
	}
	sampler.mark()

	// Everyone opens at once, as when the Drive was started again: the worst moment for it.
	began := time.Now()
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	crowd := make([]*drawer, lim.People)
	opened := make(chan error, len(crowd))
	for i := range crowd {
		d := &drawer{n: i, room: i % lim.Rooms, draws: i%3 == 0, slow: i%8 == 7}
		crowd[i] = d
		go func() { opened <- d.open(ctx, drive, place, items[d.room]) }()
	}
	for range crowd {
		if err := <-opened; err != nil {
			t.Fatalf("somebody could not open a drawing: %v", err)
		}
	}
	t.Logf("%d people opened %d drawings (%d of %s, the others of %s) at once: %s", lim.People, lim.Rooms, large,
		mib(lim.Memory*9/10), mib(each), time.Since(began).Round(time.Millisecond))
	var drawing sync.WaitGroup
	for _, d := range crowd {
		drawing.Go(func() { d.work(ctx) })
	}
	opening := sampler.mark()
	time.Sleep(15 * time.Second)
	alone := sampler.mark()

	// Then outsiders in Superit Office, as many as may be.
	pages := drive.opensOffice(t, place, folder)
	time.Sleep(15 * time.Second)
	withOffice := sampler.mark()

	// And the transfers.
	began = time.Now()
	errs := make(chan error, downloads+uploads)
	for i := range downloads {
		go func() {
			rate := 0
			if i < slowDownloads {
				rate = slowRate
			}
			sum, n, err := drive.download(place, seedItem, rate)
			if err == nil && (n != fileSize || sum != seed.sum()) {
				err = fmt.Errorf("got %d bytes that differ from Seed.bin", n)
			}
			errs <- err
		}()
	}
	for j := range uploads {
		go func() {
			p := pattern{seed: uint64(100 + j), size: fileSize}
			_, err := drive.tryUploadResumable(place, folder, fmt.Sprintf("Upload %d.bin", j+1), p, false)
			errs <- err
		}()
	}
	var failed []error
	for i := range images {
		if err := crowd[i*3%len(crowd)].paste(ctx, fmt.Sprintf("image-%d", i)); err != nil {
			failed = append(failed, fmt.Errorf("an image: %w", err))
		}
	}
	for range downloads + uploads {
		if err := <-errs; err != nil {
			failed = append(failed, fmt.Errorf("a transfer: %w", err))
		}
	}
	took := time.Since(began)
	together := sampler.mark()
	state := strings.Fields(run(t, "docker", "inspect", "-f", "{{.State.OOMKilled}} {{.State.Running}}", driveID))
	if state[0] != "false" || state[1] != "true" {
		t.Logf("just before: %s; %s; %s", opening, alone, together)
		t.Fatalf("the Drive's container: OOMKilled %s, running %s", state[0], state[1])
	}
	for _, err := range failed {
		t.Error(err)
	}
	var passed int64
	for i, p := range pages {
		if err := p.closes(); err != nil {
			t.Errorf("page %d of Superit Office: %v", i, err)
		}
		passed += p.got.Load()
	}

	var changes, heard, slowest int64
	for _, d := range crowd {
		if err := d.gone.Load(); err != nil {
			t.Errorf("person %d (slow %v) was cut off: %v", d.n, d.slow, *err)
		}
		changes += d.changes.Load()
		heard += d.heard.Load()
		slowest = max(slowest, d.slowest.Load())
	}
	stop()
	drawing.Wait()
	for _, d := range crowd {
		_ = d.ws.Close(websocket.StatusGoingAway, "")
	}
	for i := range items {
		want := map[string]int64{}
		for _, d := range crowd {
			if d.draws && d.room == i {
				want[d.id()] = d.taken.Load()
			}
		}
		if err := storage.holds(fmt.Sprintf("My files/load@example.com/Drawing %d.excalidraw", i), want); err != nil {
			t.Errorf("drawing %d: %v", i, err)
		}
	}
	cg := cgroup(t, driveID)
	peak, _ := strconv.ParseInt(strings.TrimSpace(cg["memory.peak"]), 10, 64)
	t.Logf("%d transfers of %d MiB with the drawings: %s; %d changes sent and %d messages got in it, the longest answer to a change after %s",
		downloads+uploads, fileSize>>20, took.Round(time.Millisecond), changes, heard, time.Duration(slowest).Round(time.Millisecond))
	t.Logf("peak (cgroup memory.peak, the whole run; the limit is %s): %s", limit, mib(peak))
	t.Logf("highest while everyone opened:        %s", opening)
	t.Logf("highest with the drawings alone:      %s", alone)
	t.Logf("highest with Superit Office too:      %s; %s passed on to %d pages in all", withOffice, mib(passed), len(pages))
	t.Logf("highest with the transfers too:       %s", together)
	t.Logf("memory.events: %s", strings.Join(strings.Fields(cg["memory.events"]), " "))
}

// drawing puts a drawing on the Drive whose elements take about size bytes of its memory.
func (c *client) drawing(t *testing.T, place int64, name string, size int64) int64 {
	var b bytes.Buffer
	b.WriteString(`{"type":"excalidraw","version":2,"source":"","elements":[`)
	n := int(size / (shapeSize + 256))
	for i := range n {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(shapeOf(fmt.Sprintf("s%d", i), fmt.Sprintf("b%02d%02dV", i/100, i%100), 1, ""))
	}
	b.WriteString(`],"appState":{},"files":{}}`)
	var it struct{ ID int64 }
	status, err := c.json(http.MethodPost, fmt.Sprintf("/api/places/%d/files?name=%s", place, url.QueryEscape(name)), &b, int64(b.Len()), &it)
	if err != nil || status != http.StatusCreated {
		t.Fatalf("putting %s on the Drive: %d %v", name, status, err)
	}
	return it.ID
}

func shapeOf(id, index string, version int64, image string) string {
	s := fmt.Sprintf(`{"id":%q,"type":"freedraw","index":%q,"version":%d,"versionNonce":7,"isDeleted":false,"x":1,"y":2,"width":30,"height":40`, id, index, version)
	if image != "" {
		s += fmt.Sprintf(`,"fileId":%q`, image)
	}
	s += `,"points":[`
	return s + strings.TrimSuffix(strings.Repeat("[1.25,3.5],", (shapeSize-len(s))/11), ",") + `]}`
}

// drawer is a person with a drawing open: what the page does with it, as far as the Drive sees.
type drawer struct {
	n, room     int
	draws, slow bool
	ws          *websocket.Conn
	sending     sync.Mutex

	version, taken, changes, heard, slowest atomic.Int64
	sent                                    sync.Map // when a change was sent, by its number
	gone                                    atomic.Pointer[error]
}

func (d *drawer) id() string { return fmt.Sprintf("by-%d", d.n) }

func (d *drawer) open(ctx context.Context, c *client, place, item int64) error {
	h := http.Header{"Drive-Secret": {c.secret}, "Remote-User-Id": {memberID}, "Remote-Role": {"member"}, "Origin": {driveAddress}}
	ws, _, err := websocket.Dial(ctx, fmt.Sprintf("%s/api/places/%d/items/%d/drawing", c.base, place, item), &websocket.DialOptions{HTTPHeader: h})
	if err != nil {
		return err
	}
	ws.SetReadLimit(-1)
	d.ws = ws
	what, err := d.hear(ctx)
	if err == nil && what.Type != "open" {
		err = fmt.Errorf("the first message is %q (%s)", what.Type, what.Why)
	}
	return err
}

type said struct {
	Type    string
	Why     string
	N       int64
	Refused []struct{ ID, Why string }
}

// hear takes one message, at the speed of the person's line, and says so when the Drive waits for that.
func (d *drawer) hear(ctx context.Context) (said, error) {
	kind, r, err := d.ws.Reader(ctx)
	if err != nil {
		return said{}, err
	}
	if d.slow {
		r = &throttled{r: r, rate: slowLine, start: time.Now()}
	}
	var m said
	if kind == websocket.MessageBinary {
		_, err = io.Copy(io.Discard, r)
		return m, err
	}
	b, err := io.ReadAll(r)
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, err
	}
	d.heard.Add(1)
	switch m.Type {
	case "open", "change":
		return m, d.send(ctx, `{"type":"got","of":"change"}`)
	case "pointers":
		return m, d.send(ctx, `{"type":"got","of":"pointers"}`)
	}
	return m, nil
}

func (d *drawer) send(ctx context.Context, message string) error {
	d.sending.Lock()
	defer d.sending.Unlock()
	return d.ws.Write(ctx, websocket.MessageText, []byte(message))
}

func (d *drawer) paste(ctx context.Context, id string) error {
	d.sending.Lock()
	err := d.ws.Write(ctx, websocket.MessageBinary, []byte(`{"id":"`+id+`","mimeType":"image/png","created":1,"dataURL":"data:image/png;base64,`+
		strings.Repeat("A", imageSize)+`"}`))
	d.sending.Unlock()
	if err != nil {
		return err
	}
	return d.send(ctx, fmt.Sprintf(`{"type":"change","n":0,"elements":[%s]}`, shapeOf(id, "c000"+strconv.Itoa(d.n)+"V", 1, id)))
}

// work points and draws until ctx ends, and then until the last change is taken.
func (d *drawer) work(ctx context.Context) {
	reading, done := context.WithCancel(context.Background())
	defer done()
	fail := func(err error) {
		if ctx.Err() == nil {
			d.gone.CompareAndSwap(nil, &err)
		}
	}
	go func() {
		for {
			m, err := d.hear(reading)
			if err != nil {
				fail(err)
				return
			}
			switch {
			case m.Type == "closed":
				fail(fmt.Errorf("closed: %s", m.Why))
			case m.Type == "taken" && len(m.Refused) > 0:
				fail(fmt.Errorf("refused: %+v", m.Refused))
			case m.Type == "taken" && m.N > d.taken.Load():
				if at, ok := d.sent.LoadAndDelete(m.N); ok {
					d.slowest.Store(max(d.slowest.Load(), int64(time.Since(at.(time.Time)))))
				}
				d.taken.Store(m.N)
			}
		}
	}()
	points, changes := time.NewTicker(pointEvery), time.NewTicker(changeEvery)
	defer points.Stop()
	defer changes.Stop()
	for i := 0; ; i++ {
		var err error
		select {
		case <-ctx.Done():
			for wait := time.Now(); d.taken.Load() < d.version.Load() && time.Since(wait) < 30*time.Second; {
				time.Sleep(50 * time.Millisecond)
			}
			return
		case <-points.C:
			err = d.send(reading, fmt.Sprintf(`{"type":"pointer","x":%d,"y":%d,"tool":"pointer","down":false}`, i%1000, d.n))
		case <-changes.C:
			// A page sends no more while four changes have no answer.
			if d.draws && d.version.Load()-d.taken.Load() < 4 {
				v := d.version.Add(1)
				d.sent.Store(v, time.Now())
				err = d.send(reading, fmt.Sprintf(`{"type":"change","n":%d,"elements":[%s]}`, v, shapeOf(d.id(), "a"+strconv.Itoa(d.n%10)+strconv.Itoa(d.n)+"V", v, "")))
				d.changes.Add(1)
			}
		}
		if err != nil {
			fail(err)
			return
		}
	}
}

// holds waits until a drawing on the storage has elements of the versions given.
func (w *webdav) holds(p string, want map[string]int64) error {
	var last error
	for began := time.Now(); time.Since(began) < 30*time.Second; time.Sleep(500 * time.Millisecond) {
		var segs []string
		for _, s := range strings.Split(p, "/") {
			segs = append(segs, url.PathEscape(s))
		}
		req, _ := http.NewRequest(http.MethodGet, w.root+"/"+strings.Join(segs, "/"), nil)
		req.SetBasicAuth(storageUser, storagePass)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return err
		}
		var f struct {
			Elements []struct {
				ID      string
				Version int64
			}
		}
		last = json.NewDecoder(res.Body).Decode(&f)
		res.Body.Close()
		if last != nil {
			continue
		}
		has := map[string]int64{}
		for _, e := range f.Elements {
			has[e.ID] = e.Version
		}
		for id, version := range want {
			if has[id] < version { // one more where its place in the order was settled
				last = fmt.Errorf("%s is of version %d, not %d", id, has[id], version)
			}
		}
		if last == nil {
			return nil
		}
	}
	return last
}
