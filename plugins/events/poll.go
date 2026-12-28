package events

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Limits of poll: what is read of a response, and what of it the event
// carries.
const (
	maxPollBody  = 1 << 20
	maxEventBody = 64 << 10
	pollTimeout  = 30 * time.Second
)

// runPoll GETs the URL of spec every interval and emits an event each time
// its answer, the status and the body, differs from the last one. A
// redirect is not followed: its answer is the one compared. The cursor is
// <number of changes>/<digest of the answer>, and the id of an event the
// uid of the Source and the cursor after it, so that the same change gets
// the same id after a restart. The first start only notes the answer.
func runPoll(ctx context.Context, s *source, spec map[string]any) error {
	url, _ := spec["url"].(string)
	every := interval(spec, time.Minute)
	client := &http.Client{
		Timeout: min(every, pollTimeout),
		// shortcut: no redirect is followed, so a poll never reaches
		// another host than the one of its url; up1x serve, where others
		// write Sources, needs a list of hosts a poll may reach instead.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	for {
		if err := pollStep(ctx, s, client, url); err != nil {
			s.warn(err)
		}
		if !sleep(ctx, every) {
			return nil
		}
	}
}

func pollStep(ctx context.Context, s *source, client *http.Client, url string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("poll: %w", err)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPollBody+1))
	_ = resp.Body.Close()
	if err != nil {
		return fmt.Errorf("poll: read the response: %w", err)
	}
	if len(body) > maxPollBody {
		return fmt.Errorf("poll: the response is larger than %d bytes", maxPollBody)
	}
	sum := sha256.Sum256(append([]byte(strconv.Itoa(resp.StatusCode)+"\n"), body...))
	digest := hex.EncodeToString(sum[:])
	n, last, _ := strings.Cut(s.cursor, "/")
	if s.cursor == "" {
		return s.keep(ctx, "0/"+digest)
	}
	if last == digest {
		return nil
	}
	count, _ := strconv.Atoi(n)
	cur := strconv.Itoa(count+1) + "/" + digest
	data := map[string]any{"url": url, "status": resp.StatusCode}
	if len(body) <= maxEventBody && utf8.Valid(body) {
		data["body"] = string(body)
	}
	return s.emit(ctx, typePoll, s.id(cur), time.Now(), data, cur)
}
