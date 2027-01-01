/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	lightsoutv1alpha1 "github.com/gjorgji-ts/lightsout/api/v1alpha1"
	"github.com/gjorgji-ts/lightsout/internal/constants"
)

// The crons below are unique to this file. CalculatePeriod caches by cron expression
// and not by time, so a shared pair could return another test's cached state.
const (
	lastCallUpscale   = "35 6 * * *"
	lastCallDownscale = "35 18 * * *"
	lastCallSchedule  = "lastcall-sched"
	// lastCallToken stands in for the secret part of a real webhook URL.
	lastCallToken = "T000/B000/secret-token"
)

var (
	lastCallDownscaleTime = time.Date(2026, 3, 10, 18, 35, 0, 0, time.UTC)
	// lastCallInWindow is 10 minutes before the downscale, inside a 15m window.
	lastCallInWindow = lastCallDownscaleTime.Add(-10 * time.Minute)
)

// lastCallReceiver records the body of every request and answers with status.
type lastCallReceiver struct {
	mu     sync.Mutex
	bodies [][]byte
	status int
}

func newLastCallReceiver(t *testing.T, status int) (*lastCallReceiver, *httptest.Server) {
	t.Helper()
	rcv := &lastCallReceiver{status: status}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		rcv.mu.Lock()
		rcv.bodies = append(rcv.bodies, body)
		rcv.mu.Unlock()
		w.WriteHeader(rcv.status)
	}))
	t.Cleanup(srv.Close)
	return rcv, srv
}

func (rcv *lastCallReceiver) received() [][]byte {
	rcv.mu.Lock()
	defer rcv.mu.Unlock()
	return rcv.bodies
}

func lastCallSecret(ns, address string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "hook", Namespace: ns},
		Data:       map[string][]byte{constants.LastCallAddressKey: []byte(address)},
	}
}

func lastCallConfig(secretNamespace string, format lightsoutv1alpha1.LastCallFormat) *lightsoutv1alpha1.LastCallConfig {
	return &lightsoutv1alpha1.LastCallConfig{
		Before: metav1.Duration{Duration: 15 * time.Minute},
		Webhook: lightsoutv1alpha1.LastCallWebhook{
			Format:    format,
			SecretRef: lightsoutv1alpha1.LastCallSecretRef{Name: "hook", Namespace: secretNamespace},
		},
	}
}

func TestLastCallDue(t *testing.T) {
	cfg := lastCallConfig("ops", "")
	opens := lastCallDownscaleTime.Add(-15 * time.Minute)
	sent := &lightsoutv1alpha1.LastCallStatus{DownscaleTime: metav1.NewTime(lastCallDownscaleTime)}
	earlier := &lightsoutv1alpha1.LastCallStatus{DownscaleTime: metav1.NewTime(lastCallDownscaleTime.Add(-24 * time.Hour))}

	tests := []struct {
		name        string
		cfg         *lightsoutv1alpha1.LastCallConfig
		status      *lightsoutv1alpha1.LastCallStatus
		scaleUp     bool
		now         time.Time
		wantDue     bool
		wantOpensAt time.Time
	}{
		{name: "no lastCall", now: lastCallInWindow, scaleUp: true},
		{name: "before window", cfg: cfg, scaleUp: true, now: opens.Add(-time.Hour), wantOpensAt: opens},
		{name: "window opens", cfg: cfg, scaleUp: true, now: opens, wantDue: true},
		{name: "inside window", cfg: cfg, scaleUp: true, now: lastCallInWindow, wantDue: true},
		{name: "sent for this downscale", cfg: cfg, status: sent, scaleUp: true, now: lastCallInWindow},
		{name: "sent for an earlier downscale", cfg: cfg, status: earlier, scaleUp: true, now: lastCallInWindow, wantDue: true},
		{name: "schedule down", cfg: cfg, now: lastCallInWindow},
		{name: "downscale reached", cfg: cfg, scaleUp: true, now: lastCallDownscaleTime},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			due, opensAt := lastCallDue(tt.cfg, tt.status, tt.scaleUp, lastCallDownscaleTime, tt.now)
			if due != tt.wantDue {
				t.Errorf("lastCallDue() due = %v, want %v", due, tt.wantDue)
			}
			if !opensAt.Equal(tt.wantOpensAt) {
				t.Errorf("lastCallDue() opensAt = %v, want %v", opensAt, tt.wantOpensAt)
			}
		})
	}
}

func TestDownscaleNamespaces(t *testing.T) {
	holds := map[string]hold{
		"held-past":   {up: true, until: lastCallDownscaleTime.Add(time.Hour)},
		"held-before": {up: true, until: lastCallDownscaleTime.Add(-time.Minute)},
		"held-off":    {up: false, until: lastCallDownscaleTime.Add(time.Hour)},
	}
	got := downscaleNamespaces([]string{"dev", "held-past", "held-before", "held-off"}, holds, lastCallDownscaleTime)
	want := "dev held-before held-off"
	if strings.Join(got, " ") != want {
		t.Errorf("downscaleNamespaces() = %v, want %s", got, want)
	}
}

func TestLastCallBody(t *testing.T) {
	notice := lastCallNotice{
		Kind:          "LightsOutSchedule",
		ScheduleName:  "nightly",
		Namespaces:    []string{"dev", "qa"},
		DownscaleTime: lastCallDownscaleTime,
		Command:       keepOnCommand([]string{"dev", "qa"}, lastCallDownscaleTime.Add(constants.LastCallKeepOn)),
	}
	wantCommand := "kubectl annotate namespace dev qa " + constants.LightsOnUntilAnnotation + "=2026-03-10T20:35:00Z --overwrite"
	if notice.Command != wantCommand {
		t.Fatalf("keepOnCommand() = %q, want %q", notice.Command, wantCommand)
	}
	wantHeadline := "Last call: 2 namespaces go dark at 2026-03-10 18:35 UTC"
	if got := notice.headline(); got != wantHeadline {
		t.Fatalf("headline() = %q, want %q", got, wantHeadline)
	}
	wantKeepOn := "To keep them on until 2026-03-10 20:35 UTC, run:"
	if got := notice.keepOnLine(); got != wantKeepOn {
		t.Fatalf("keepOnLine() = %q, want %q", got, wantKeepOn)
	}
	single := notice
	single.Namespaces = []string{"dev"}
	if got := single.headline(); got != "Last call: 1 namespace goes dark at 2026-03-10 18:35 UTC" {
		t.Errorf("headline() for one namespace = %q, want the singular form", got)
	}
	if got := single.keepOnLine(); !strings.HasPrefix(got, "To keep it on") {
		t.Errorf("keepOnLine() for one namespace = %q, want \"To keep it on\"", got)
	}

	tests := []struct {
		format lightsoutv1alpha1.LastCallFormat
		check  func(t *testing.T, body map[string]any)
	}{
		{format: lightsoutv1alpha1.LastCallFormatGeneric, check: func(t *testing.T, body map[string]any) {
			if body["schedule"] != "nightly" || body["command"] != wantCommand || body["downscaleTime"] != "2026-03-10T18:35:00Z" {
				t.Errorf("generic body = %v, want schedule, command and downscaleTime", body)
			}
			if text, _ := body["text"].(string); !strings.HasPrefix(text, wantHeadline+". "+wantKeepOn) {
				t.Errorf("generic text = %q, want the headline and the keep-on line", text)
			}
		}},
		{format: lightsoutv1alpha1.LastCallFormatSlack, check: func(t *testing.T, body map[string]any) {
			text, _ := body["text"].(string)
			if len(body) != 1 || !strings.Contains(text, "```"+wantCommand+"```") {
				t.Errorf("slack body = %v, want only text with the command in a code block", body)
			}
			for _, want := range []string{"*" + wantHeadline + "*", "`nightly` (LightsOutSchedule)", "`dev`, `qa`", wantKeepOn} {
				if !strings.Contains(text, want) {
					t.Errorf("slack text = %q, want it to contain %q", text, want)
				}
			}
		}},
		{format: lightsoutv1alpha1.LastCallFormatTeams, check: func(t *testing.T, body map[string]any) {
			attachments, _ := body["attachments"].([]any)
			if body["type"] != "message" || len(attachments) != 1 {
				t.Fatalf("teams body = %v, want a message with one attachment", body)
			}
			card, _ := attachments[0].(map[string]any)
			if card["contentType"] != "application/vnd.microsoft.card.adaptive" {
				t.Errorf("teams contentType = %v, want the Adaptive Card type", card["contentType"])
			}
			content, _ := card["content"].(map[string]any)
			elements, _ := content["body"].([]any)
			if len(elements) != 4 {
				t.Fatalf("teams card has %d elements, want 4 (heading, facts, keep-on line, command)", len(elements))
			}
			heading, _ := elements[0].(map[string]any)
			if text, _ := heading["text"].(string); !strings.HasSuffix(text, wantHeadline) || heading["weight"] != "Bolder" {
				t.Errorf("teams heading = %v, want bold %q", heading, wantHeadline)
			}
			facts, _ := elements[1].(map[string]any)
			if facts["type"] != "FactSet" {
				t.Errorf("teams element 1 = %v, want a FactSet", facts)
			}
			command, _ := elements[3].(map[string]any)
			if command["text"] != wantCommand || command["fontType"] != "Monospace" {
				t.Errorf("teams command = %v, want %q in Monospace", command, wantCommand)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(string(tt.format), func(t *testing.T) {
			raw, err := lastCallBody(lightsoutv1alpha1.LastCallWebhook{Format: tt.format}, notice)
			if err != nil {
				t.Fatalf("lastCallBody() error: %v", err)
			}
			var body map[string]any
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Fatalf("lastCallBody() returned invalid JSON: %v", err)
			}
			tt.check(t, body)
		})
	}
}

func TestLastCall_Failures(t *testing.T) {
	_, failing := newLastCallReceiver(t, http.StatusInternalServerError)
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()

	tests := []struct {
		name            string
		objects         []client.Object
		secretNamespace string
		wantMessage     string
	}{
		{name: "receiver error", objects: []client.Object{lastCallSecret("ops", failing.URL+"/"+lastCallToken)}, secretNamespace: "ops", wantMessage: "500"},
		{name: "receiver down", objects: []client.Object{lastCallSecret("ops", closed.URL+"/"+lastCallToken)}, secretNamespace: "ops", wantMessage: "posting last call"},
		{name: "missing secret", secretNamespace: "ops", wantMessage: "not found"},
		{name: "no URL scheme", objects: []client.Object{lastCallSecret("ops", "hooks.example.com/"+lastCallToken)}, secretNamespace: "ops", wantMessage: "no http or https URL"},
		{name: "no secret namespace", wantMessage: "secretRef.namespace is empty"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := fake.NewClientBuilder().WithScheme(alwaysOnScheme()).WithObjects(tt.objects...).Build()
			rec := events.NewFakeRecorder(5)
			label := "failures-" + tt.name
			status, _ := lastCall(context.Background(), c, rec, lastCallInput{
				ScheduleObj:     &lightsoutv1alpha1.LightsOutSchedule{ObjectMeta: metav1.ObjectMeta{Name: lastCallSchedule}},
				Kind:            "LightsOutSchedule",
				ScheduleName:    lastCallSchedule,
				MetricLabel:     label,
				Config:          lastCallConfig(tt.secretNamespace, ""),
				SecretNamespace: tt.secretNamespace,
				Namespaces:      []string{"dev"},
				ScaleUp:         true,
				NextDownscale:   lastCallDownscaleTime,
				Now:             lastCallInWindow,
			})
			if status == nil || status.Result != lightsoutv1alpha1.LastCallResultFailed {
				t.Fatalf("lastCall() status = %+v, want Failed", status)
			}
			if !strings.Contains(status.Message, tt.wantMessage) {
				t.Errorf("lastCall() message = %q, want it to contain %q", status.Message, tt.wantMessage)
			}
			if strings.Contains(status.Message, "secret-token") {
				t.Errorf("lastCall() message = %q, leaks the webhook URL", status.Message)
			}
			if got := testutil.ToFloat64(LastCallsTotal.WithLabelValues(label, "failed")); got != 1 {
				t.Errorf("lightsout_lastcall_total{result=failed} = %v, want 1", got)
			}
			if n := countEvents(rec, constants.EventReasonLastCallFailed); n != 1 {
				t.Errorf("LastCallFailed events = %d, want 1", n)
			}
		})
	}
}

func TestReconcile_LastCall(t *testing.T) {
	rcv, srv := newLastCallReceiver(t, http.StatusOK)
	until := lastCallDownscaleTime.Add(time.Hour).Format(time.RFC3339)
	schedule := &lightsoutv1alpha1.LightsOutSchedule{
		ObjectMeta: metav1.ObjectMeta{Name: lastCallSchedule, Finalizers: []string{constants.FinalizerName}},
		Spec: lightsoutv1alpha1.LightsOutScheduleSpec{
			LightsOutScheduleCore: lightsoutv1alpha1.LightsOutScheduleCore{
				Upscale:   lastCallUpscale,
				Downscale: lastCallDownscale,
				LastCall:  lastCallConfig("ops", lightsoutv1alpha1.LastCallFormatGeneric),
			},
			Namespaces: []string{"dev", "qa"},
		},
	}
	c := fake.NewClientBuilder().WithScheme(alwaysOnScheme()).
		WithObjects(
			schedule,
			lastCallSecret("ops", srv.URL),
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "dev"}},
			// qa stays on past the downscale, so the notice leaves it out.
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "qa", Annotations: map[string]string{constants.LightsOnUntilAnnotation: until}}},
			rehearsalDeployment("app", "dev", 2, nil),
		).
		WithStatusSubresource(schedule).Build()
	rec := events.NewFakeRecorder(20)
	now := lastCallDownscaleTime.Add(-95 * time.Minute)
	r := &LightsOutScheduleReconciler{Client: c, Recorder: rec, TimeFunc: func() time.Time { return now }}
	req := ctrl.Request{NamespacedName: client.ObjectKey{Name: lastCallSchedule}}

	// Before the window: no notice, requeue when the window opens. Nothing scales in
	// an up period, so the requeue is exact.
	result, err := r.Reconcile(context.Background(), req)
	if err != nil {
		t.Fatalf("Reconcile() before window: %v", err)
	}
	if want := 80 * time.Minute; result.RequeueAfter != want {
		t.Errorf("Reconcile() RequeueAfter = %v, want %v", result.RequeueAfter, want)
	}
	if n := len(rcv.received()); n != 0 {
		t.Fatalf("receiver got %d requests before the window, want 0", n)
	}

	// Inside the window, twice: one notice only.
	now = lastCallInWindow
	for range 2 {
		if _, err := r.Reconcile(context.Background(), req); err != nil {
			t.Fatalf("Reconcile() inside window: %v", err)
		}
	}
	bodies := rcv.received()
	if len(bodies) != 1 {
		t.Fatalf("receiver got %d requests, want 1", len(bodies))
	}
	var notice genericNotice
	if err := json.Unmarshal(bodies[0], &notice); err != nil {
		t.Fatalf("notice is not JSON: %v", err)
	}
	if strings.Join(notice.Namespaces, " ") != "dev" || notice.Schedule != lastCallSchedule {
		t.Errorf("notice = %+v, want schedule %s and namespaces [dev]", notice, lastCallSchedule)
	}

	var got lightsoutv1alpha1.LightsOutSchedule
	if err := c.Get(context.Background(), req.NamespacedName, &got); err != nil {
		t.Fatalf("get schedule: %v", err)
	}
	if got.Status.LastCall == nil || got.Status.LastCall.Result != lightsoutv1alpha1.LastCallResultSent ||
		!got.Status.LastCall.DownscaleTime.Equal(&metav1.Time{Time: lastCallDownscaleTime}) {
		t.Errorf("status.lastCall = %+v, want Sent for %v", got.Status.LastCall, lastCallDownscaleTime)
	}
	if replicas := replicasOf(t, c, "dev", "app"); replicas != 2 {
		t.Errorf("dev/app replicas = %d, want 2 before the downscale", replicas)
	}
	if n := countEvents(rec, constants.EventReasonLastCallSent); n != 1 {
		t.Errorf("LastCallSent events = %d, want 1", n)
	}
}

func TestNamespaceScheduleReconcile_LastCall(t *testing.T) {
	tests := []struct {
		name         string
		nsAnnotation map[string]string
		wantRequests int
	}{
		{name: "sends to own namespace", wantRequests: 1},
		{
			name:         "lights-on hold past downscale",
			nsAnnotation: map[string]string{constants.LightsOnUntilAnnotation: lastCallDownscaleTime.Add(time.Hour).Format(time.RFC3339)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rcv, srv := newLastCallReceiver(t, http.StatusOK)
			schedule := &lightsoutv1alpha1.LightsOutNamespaceSchedule{
				ObjectMeta: metav1.ObjectMeta{Name: lastCallSchedule, Namespace: "dev", Finalizers: []string{constants.FinalizerName}},
				Spec: lightsoutv1alpha1.LightsOutNamespaceScheduleSpec{
					LightsOutScheduleCore: lightsoutv1alpha1.LightsOutScheduleCore{
						Upscale:   lastCallUpscale,
						Downscale: lastCallDownscale,
						LastCall:  lastCallConfig("", lightsoutv1alpha1.LastCallFormatSlack),
					},
				},
			}
			c := fake.NewClientBuilder().WithScheme(alwaysOnScheme()).
				WithObjects(
					schedule,
					lastCallSecret("dev", srv.URL),
					&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "dev", Annotations: tt.nsAnnotation}},
				).
				WithStatusSubresource(schedule).Build()
			r := &LightsOutNamespaceScheduleReconciler{Client: c, Recorder: events.NewFakeRecorder(20), TimeFunc: func() time.Time { return lastCallInWindow }}
			if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(schedule)}); err != nil {
				t.Fatalf("Reconcile(): %v", err)
			}
			if n := len(rcv.received()); n != tt.wantRequests {
				t.Errorf("receiver got %d requests, want %d", n, tt.wantRequests)
			}
		})
	}
}

func TestNamespaceScheduleSecretNamespace(t *testing.T) {
	t.Setenv(constants.PodNamespaceEnv, "lightsout-system")
	schedule := func(secretNamespace string) *lightsoutv1alpha1.LightsOutNamespaceSchedule {
		return &lightsoutv1alpha1.LightsOutNamespaceSchedule{
			ObjectMeta: metav1.ObjectMeta{Name: "nightly", Namespace: "team-a"},
			Spec: lightsoutv1alpha1.LightsOutNamespaceScheduleSpec{LightsOutScheduleCore: lightsoutv1alpha1.LightsOutScheduleCore{
				LastCall: &lightsoutv1alpha1.LastCallConfig{Webhook: lightsoutv1alpha1.LastCallWebhook{
					SecretRef: lightsoutv1alpha1.LastCallSecretRef{Name: "hook", Namespace: secretNamespace},
				}},
			}},
		}
	}
	tests := []struct {
		name            string
		secretNamespace string
		want            string
	}{
		{name: "empty reads own namespace", want: "team-a"},
		{name: "operator namespace", secretNamespace: "lightsout-system", want: "lightsout-system"},
		{name: "another team falls back to own namespace", secretNamespace: "team-b", want: "team-a"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := namespaceScheduleSecretNamespace(schedule(tt.secretNamespace)); got != tt.want {
				t.Errorf("namespaceScheduleSecretNamespace() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestLastCallNotice_TimezoneAndCap(t *testing.T) {
	skopje, err := time.LoadLocation("Europe/Skopje")
	if err != nil {
		t.Fatalf("LoadLocation() error: %v", err)
	}
	namespaces := make([]string, 60)
	for i := range namespaces {
		namespaces[i] = fmt.Sprintf("ns-%02d", i)
	}
	n := lastCallNotice{
		Kind: "LightsOutSchedule", ScheduleName: "nightly", Namespaces: namespaces,
		DownscaleTime: lastCallDownscaleTime, Location: skopje,
	}
	n.Command = keepOnCommand(n.listed(), lastCallDownscaleTime.Add(constants.LastCallKeepOn))

	if got, want := n.headline(), "Last call: 60 namespaces go dark at 2026-03-10 19:35 CET (2026-03-10 18:35 UTC)"; got != want {
		t.Errorf("headline() = %q, want %q", got, want)
	}
	if got, want := n.keepOnLine(), "To keep the 50 listed namespaces on until 2026-03-10 21:35 CET (2026-03-10 20:35 UTC), run:"; got != want {
		t.Errorf("keepOnLine() = %q, want %q", got, want)
	}
	if !strings.Contains(n.Command, "ns-49 ") || strings.Contains(n.Command, "ns-50") {
		t.Errorf("keepOnCommand() = %q, want ns-00 to ns-49 only", n.Command)
	}
	if text := slackText(n); !strings.Contains(text, "`ns-49` and 10 more\n") {
		t.Errorf("slackText() = %q, want the list to end with \"`ns-49` and 10 more\"", text)
	}
}

func TestLastCall_SlackBot(t *testing.T) {
	const token = "xoxb-secret-token"
	tests := []struct {
		name       string
		answer     string
		wantResult lightsoutv1alpha1.LastCallResult
		wantMsg    string
	}{
		{name: "ok", answer: `{"ok":true}`, wantResult: lightsoutv1alpha1.LastCallResultSent},
		{name: "not in channel", answer: `{"ok":false,"error":"not_in_channel"}`, wantResult: lightsoutv1alpha1.LastCallResultFailed, wantMsg: "not_in_channel"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotAuth string
			var gotBody struct{ Channel, Text string }
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotAuth = r.Header.Get("Authorization")
				_ = json.NewDecoder(r.Body).Decode(&gotBody)
				_, _ = io.WriteString(w, tt.answer)
			}))
			t.Cleanup(srv.Close)
			saved := slackPostMessageURL
			slackPostMessageURL = srv.URL
			t.Cleanup(func() { slackPostMessageURL = saved })

			secret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: "hook", Namespace: "ops"},
				Data:       map[string][]byte{constants.LastCallTokenKey: []byte(token)},
			}
			cfg := lastCallConfig("ops", lightsoutv1alpha1.LastCallFormatSlackBot)
			cfg.Webhook.Channel = "#platform"
			c := fake.NewClientBuilder().WithScheme(alwaysOnScheme()).WithObjects(secret).Build()
			status, _ := lastCall(context.Background(), c, events.NewFakeRecorder(5), lastCallInput{
				ScheduleObj:     &lightsoutv1alpha1.LightsOutSchedule{ObjectMeta: metav1.ObjectMeta{Name: lastCallSchedule}},
				Kind:            "LightsOutSchedule",
				ScheduleName:    lastCallSchedule,
				MetricLabel:     "slack-bot-" + tt.name,
				Config:          cfg,
				SecretNamespace: "ops",
				Namespaces:      []string{"dev"},
				ScaleUp:         true,
				NextDownscale:   lastCallDownscaleTime,
				Now:             lastCallInWindow,
			})
			if status == nil || status.Result != tt.wantResult {
				t.Fatalf("lastCall() status = %+v, want %s", status, tt.wantResult)
			}
			if !strings.Contains(status.Message, tt.wantMsg) || strings.Contains(status.Message, token) {
				t.Errorf("lastCall() message = %q, want %q and no token", status.Message, tt.wantMsg)
			}
			if gotAuth != "Bearer "+token {
				t.Errorf("Authorization header = %q, want the bot token", gotAuth)
			}
			if gotBody.Channel != "#platform" || !strings.Contains(gotBody.Text, "Last call: 1 namespace goes dark") {
				t.Errorf("chat.postMessage body = %+v, want channel #platform and the notice text", gotBody)
			}
		})
	}
}

func TestRecordLastCallEvent_Plural(t *testing.T) {
	for _, tt := range []struct {
		namespaces []string
		want       string
	}{
		{namespaces: []string{"dev"}, want: "to 1 namespace"},
		{namespaces: []string{"dev", "qa"}, want: "to 2 namespaces"},
	} {
		rec := events.NewFakeRecorder(1)
		recordLastCallEvent(rec, &lightsoutv1alpha1.LightsOutSchedule{}, lastCallNotice{Namespaces: tt.namespaces, DownscaleTime: lastCallDownscaleTime}, nil)
		if got := <-rec.Events; !strings.HasSuffix(got, tt.want) {
			t.Errorf("recordLastCallEvent() event = %q, want it to end with %q", got, tt.want)
		}
	}
}
