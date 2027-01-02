package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"scnet2api/internal/scnet"
)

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
