package screencast

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// cpuSeconds returns the CPU time a process has used, in seconds.
func cpuSeconds(pid int) float64 {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0
	}
	s := string(stat)
	fields := strings.Fields(s[strings.LastIndexByte(s, ')')+1:])
	if len(fields) < 13 {
		return 0
	}
	utime, _ := strconv.ParseFloat(fields[11], 64)
	stime, _ := strconv.ParseFloat(fields[12], 64)
	return (utime + stime) / 100 // USER_HZ
}

func childPID(name string) int {
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			continue
		}
		s := string(stat)
		open, close := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')')
		fields := strings.Fields(s[close+1:])
		if len(fields) > 1 && s[open+1:close] == name && fields[1] == strconv.Itoa(os.Getpid()) {
			return pid
		}
	}
	return 0
}

// TestMeasure produces the table of docs/spikes/screen-streaming.md: for
// each encoder and kind of content, the latency from the program drawing a
// frame to the browser having painted it, what goes over the wire, and the
// CPU time of everything on the node's side, in percent of one core.
//
//	GALACTUS_SCREENCAST_MEASURE=1 go test -run TestMeasure -v ./internal/screencast/
func TestMeasure(t *testing.T) {
	if os.Getenv("GALACTUS_SCREENCAST_MEASURE") == "" {
		t.Skip("set GALACTUS_SCREENCAST_MEASURE=1 to run")
	}
	needTools(t, "sway", "ffmpeg")
	b := startBrowser(t)
	type config struct {
		name, mode string
		o          Options
	}
	configs := []config{
		{"H.264 h264_vaapi, 30 fps", "h264", Options{Encoder: "h264_vaapi"}},
		{"H.264 libx264 ultrafast, 30 fps", "h264", Options{Encoder: "software"}},
		{"H.264 libx264 veryfast, 30 fps", "h264", Options{Encoder: "software", Preset: "veryfast"}},
		{"H.264 h264_vaapi, 60 fps", "h264", Options{Encoder: "h264_vaapi", FPS: 60}},
		{"MJPEG built-in, 10 fps", "mjpeg", Options{}},
		{"MJPEG built-in, 30 fps", "mjpeg", Options{MJPEGFPS: 30}},
	}
	var rows []string
	for _, content := range []string{"desktop", "full"} {
		d := newDisplay(t, DisplayOptions{NoXwayland: true})
		mode := ""
		if content == "full" {
			mode = "full"
		}
		c := startClient(t, d, mode)
		{
			// What the display costs with nobody watching.
			pids := map[string]int{"helper": os.Getpid(), "sway": d.cmd.Process.Pid, "client": c.cmd.Process.Pid}
			start := map[string]float64{}
			for k, pid := range pids {
				start[k] = cpuSeconds(pid)
			}
			time.Sleep(5 * time.Second)
			row := fmt.Sprintf("| %-7s | %-32s |            - |    - |      - | %4.1f |    - | %4.1f | (client %4.1f)", content, "no viewer",
				(cpuSeconds(pids["helper"])-start["helper"])/5*100, (cpuSeconds(pids["sway"])-start["sway"])/5*100, (cpuSeconds(pids["client"])-start["client"])/5*100)
			t.Log(row)
			rows = append(rows, row)
		}
		for _, cfg := range configs {
			o := cfg.o
			o.Display = d
			s, url := serve(t, o)
			b.navigate(url + "/?mode=" + cfg.mode)
			b.until("frames", fmt.Sprintf("window.screencast && window.screencast.mode === %q && window.screencast.frames > 30", cfg.mode))
			b.eval(installLatencyProbeJS, nil)
			var before, after struct{ Frames, Bytes float64 }
			b.eval("({Frames: window.screencast.frames, Bytes: window.screencast.bytes})", &before)
			ffmpeg := childPID("ffmpeg")
			pids := map[string]int{"helper": os.Getpid(), "ffmpeg": ffmpeg, "sway": d.cmd.Process.Pid, "client": c.cmd.Process.Pid}
			start := map[string]float64{}
			for k, pid := range pids {
				start[k] = cpuSeconds(pid)
			}
			t0 := time.Now()
			time.Sleep(10 * time.Second)
			dt := time.Since(t0).Seconds()
			cpu := map[string]float64{}
			for k, pid := range pids {
				cpu[k] = (cpuSeconds(pid) - start[k]) / dt * 100
			}
			b.eval("({Frames: window.screencast.frames, Bytes: window.screencast.bytes})", &after)
			var ages []float64
			b.eval("window.__ages", &ages)
			row := fmt.Sprintf("| %-7s | %-32s | %3.0f / %3.0f ms | %4.1f | %6.0f | %4.1f | %4.1f | %4.1f | (client %4.1f)",
				content, cfg.name, percentile(ages, 0.5), percentile(ages, 0.95),
				(after.Frames-before.Frames)/dt, (after.Bytes-before.Bytes)*8/dt/1000,
				cpu["helper"], cpu["ffmpeg"], cpu["sway"], cpu["client"])
			t.Log(row)
			rows = append(rows, row)
			b.navigate("about:blank")
			s.Close()
		}
		_ = d.Close()
	}
	t.Log("\n| content | stream | latency median / p95 | fps | kbit/s | CPU helper % | CPU ffmpeg % | CPU sway % |\n" + strings.Join(rows, "\n"))
}
