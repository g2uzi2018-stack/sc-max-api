package server

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"scnet2api/internal/scnet"
	"scnet2api/internal/store"
)

func TestApprovedWindow(t *testing.T) {
	s := tempServer(t)
	var writes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/acx/operation/market/activity/published/list":
			fmt.Fprint(w, `{"code":0,"data":{"records":[{"marketActivityId":"winter","activityName":"开年福利","hasResource":true,"status":"enable","endTime":"2099-01-31 23:59:59"}]}}`)
		case "/acx/market/coupon/redeem-status":
			fmt.Fprint(w, `{"code":0,"data":false}`)
		case "/acx/market/coupon/claim-and-redeem":
			writes.Add(1)
			http.Error(w, "unconfirmed", 400)
		default:
			t.Error("unexpected request")
		}
	}))
	defer srv.Close()
	s.Up.WebOrigin = srv.URL
	s.Store.UpsertAccount(&scnet.Account{ID: "test", Enabled: true, Session: &scnet.Session{Cookie: "test", AccessJWT: "test", IssuedAt: time.Now().Unix()}})
	for _, prefix := range []string{"other|winter|开年福利|2099", "test|winter|开年福利|2098", "test|other|开年福利|2099", "test|winter|开年福利|2099"} {
		sum := sha256.Sum256([]byte(strings.ReplaceAll(prefix, "|", "\x00") + "-01-31 23:59:59"))
		if err := os.WriteFile(filepath.Join(filepath.Dir(s.Store.Path()), "free-direct.sha256"), []byte(fmt.Sprintf("%x", sum)), 0600); err != nil {
			t.Fatal(err)
		}
		st, err := s.CheckinAccount(context.Background(), "test", false)
		if err != nil || st == nil || st.SuccessDay != "" || (writes.Load() == 1) != (prefix == "test|winter|开年福利|2099") {
			t.Fatal("approval scope mismatch", writes.Load())
		}
	}
}

func TestFreeDirectAttempt(t *testing.T) {
	s := tempServer(t)
	var writes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/acx/operation/market/activity/published/list":
			w.Write([]byte(`{"code":0,"data":{"records":[{"marketActivityId":"winter","activityName":"开年福利","activityDesc":"免费直接领取","eligible":true,"hasResource":true,"status":"enable"}]}}`))
		case "/acx/market/coupon/redeem-status":
			w.Write([]byte(`{"code":0,"data":false}`))
		case "/acx/market/coupon/claim-and-redeem":
			writes.Add(1)
			http.Error(w, "unconfirmed", 400)
		default:
			t.Error("unexpected probe")
		}
	}))
	defer srv.Close()
	s.Up.WebOrigin = srv.URL
	s.Store.UpsertAccount(&scnet.Account{ID: "test", Enabled: true, Session: &scnet.Session{Cookie: "test", AccessJWT: "test", IssuedAt: time.Now().Unix()}})
	for i := 0; i < 2; i++ {
		st, err := s.CheckinAccount(context.Background(), "test", false)
		if err != nil || st == nil || st.SuccessDay != "" || st.ClaimedCount != 0 || writes.Load() != 1 {
			t.Fatal("expected one unconfirmed attempt, no daily success; writes", writes.Load())
		}
		if i == 0 {
			reopened, err := store.Open(s.Store.Path())
			if err != nil {
				t.Fatal(err)
			}
			s = New(reopened)
			s.Up.WebOrigin = srv.URL
			s.Store.UpdateAccount("test", func(a *scnet.Account) { a.Checkin = nil })
		} else if st.Status != "review" {
			t.Error("duplicate should be skipped")
		}
	}
}

func TestReviewSchedule(t *testing.T) {
	now := time.Date(2027, 1, 1, 15, 45, 0, 0, time.UTC)
	a := &scnet.Account{Enabled: true, DesktopToken: "test", Checkin: &scnet.CheckinStatus{Day: scnet.BeijingDay(now), Status: "review", CheckedAt: now.Unix()}}
	if NeedsAutoCheckin(a, now.Add(10*time.Minute)) || !NeedsAutoCheckin(a, now.Add(15*time.Minute)) {
		t.Error("review must back off until Beijing midnight")
	}
	now = now.Add(time.Hour)
	a.Checkin.CheckedAt = now.Unix()
	a.Checkin.Day = scnet.BeijingDay(now)
	if NeedsAutoCheckin(a, now.Add(3599*time.Second)) || !NeedsAutoCheckin(a, now.Add(time.Hour)) {
		t.Error("hourly review")
	}
}

func TestReviewAcrossDays(t *testing.T) {
	s := tempServer(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/acx/operation/market/activity/published/list":
			_, _ = w.Write([]byte(`{"code":0,"data":{"records":[{"marketActivityId":"winter","activityName":"开年福利","hasResource":true,"status":"enable"}]}}`))
		case "/acx/market/coupon/redeem-status":
			_, _ = w.Write([]byte(`{"code":0,"data":false}`))
		default:
			t.Error("unexpected write or probe")
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	s.Up.WebOrigin = srv.URL
	now := time.Now()
	day := scnet.BeijingDay(now.Add(-24 * time.Hour))
	s.Store.UpsertAccount(&scnet.Account{
		ID: "test", Enabled: true,
		Session: &scnet.Session{Cookie: "test", AccessJWT: "test", IssuedAt: now.Unix()},
		Checkin: &scnet.CheckinStatus{Day: day, Items: []scnet.ActivityClaimItem{{ActivityCode: "winter", RedeemState: "claimed"}}},
	})
	for i := 0; i < 2; i++ {
		st, err := s.CheckinAccount(context.Background(), "test", false)
		if err != nil || st == nil || st.Status != "review" || len(st.Items) != 1 || st.Items[0].RedeemState != "unclaimed" {
			t.Fatal("unable to observe benefit")
		}
		if s.Store.Account("test").Checkin.Items[0].ChangeDay != st.Day || st.SuccessDay != "" || st.Items[0].Daily {
			t.Error("lost cross-day signal or promoted unknown activity")
		}
	}
}
