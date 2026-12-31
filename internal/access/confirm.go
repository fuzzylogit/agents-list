package access

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
)

// ConfirmHandler and ConfirmClient carry Confirm between programs over plain
// HTTP. They are for local tests on loopback addresses: there is no login.
// The host protocol replaces them.
func ConfirmHandler(p Part) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		epoch, err := strconv.ParseInt(r.FormValue("epoch"), 10, 64)
		if r.Method != http.MethodPost || err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if err := p.Confirm(r.Context(), r.FormValue("job"), epoch); err != nil {
			http.Error(w, "not confirmed", http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

type ConfirmClient struct{ Addr string }

func (c ConfirmClient) Confirm(ctx context.Context, jobID string, epoch int64) error {
	q := url.Values{"job": {jobID}, "epoch": {strconv.FormatInt(epoch, 10)}}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+c.Addr+"/?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("not confirmed: %s", resp.Status)
	}
	return nil
}
