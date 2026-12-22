package main

import (
	"fmt"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Synthetic tool output of the kinds capture masks: source, JSON, logs, git and grep output.
// Keyword-heavy on purpose (key, token, secret, api), so many rules get past their prefilter.
var memdBenchTexts = map[string]func(i int) string{
	"source": func(i int) string {
		return fmt.Sprintf("func handler%d(w http.ResponseWriter, r *http.Request) {\n\tapiKey := os.Getenv(\"API_KEY\")\n\ttoken, err := auth.Token(r.Context(), %d)\n\tif err != nil {\n\t\treturn fmt.Errorf(\"client secret: %%w\", err)\n\t}\n}\n", i, i)
	},
	"json": func(i int) string {
		return fmt.Sprintf("{\"id\":\"3f2b9c1e-%04d-4a7d-9e2b-1c4d5e6f7a8b\",\"input_tokens\": %d,\"url\":\"https://api.example.com/v1/keys/%d\",\"access\":\"public\"}\n", i%10000, i, i)
	},
	"log": func(i int) string {
		return fmt.Sprintf("2026-12-22T10:%02d:00Z INFO request done path=/srv/app/internal/auth/session.go commit=30471faefa796cec688144b5d754565980bc1113 ms=%d\n", i%60, i)
	},
}

func memdBenchText(kind string, size int) string {
	var b strings.Builder
	for i := 0; b.Len() < size; i++ {
		b.WriteString(memdBenchTexts[kind](i))
	}
	return b.String()
}

// memdBenchCPU is the process's user and system CPU time so far.
func memdBenchCPU() time.Duration {
	var u syscall.Rusage
	syscall.Getrusage(syscall.RUSAGE_SELF, &u)
	return time.Duration(u.Utime.Nano() + u.Stime.Nano())
}

// BenchmarkMemdRedact is the cost added to every captured tool call:
//
//	CGO_ENABLED=1 go test ./cmd/memory -run '^$' -bench MemdRedact -benchmem
func BenchmarkMemdRedact(b *testing.B) {
	for _, kind := range []string{"source", "json", "log"} {
		for _, size := range []int{2 << 10, 30 << 10, 500 << 10} {
			s := memdBenchText(kind, size)
			b.Run(fmt.Sprintf("%s/%dK", kind, size>>10), func(b *testing.B) {
				b.SetBytes(int64(len(s)))
				// cpu-ms/op is steadier than wall time on a busy machine.
				from := memdBenchCPU()
				for b.Loop() {
					memdRedact(s)
				}
				b.ReportMetric(float64(memdBenchCPU()-from)/1e6/float64(b.N), "cpu-ms/op")
			})
		}
	}
}
