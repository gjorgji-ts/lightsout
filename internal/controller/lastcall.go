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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	lightsoutv1alpha1 "github.com/gjorgji-ts/lightsout/api/v1alpha1"
	"github.com/gjorgji-ts/lightsout/internal/constants"
)

// maxLastCallNamespaces caps the namespaces that the notice lists and that the keep-on
// command names. Slack and Teams reject a message over a few tens of kilobytes.
const maxLastCallNamespaces = 50

// slackPostMessageURL is the Slack API method that the slack-bot format calls. Tests
// point it at a local server.
var slackPostMessageURL = "https://slack.com/api/chat.postMessage"

// lastCallHTTPClient sends every last call. It follows no redirect: the Secret names
// the receiver, and a redirect could send the notice somewhere else.
var lastCallHTTPClient = &http.Client{
	Timeout: constants.LastCallTimeout,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// lastCallInput is what a reconciler knows about the coming downscale.
type lastCallInput struct {
	ScheduleObj runtime.Object
	// Kind is LightsOutSchedule or LightsOutNamespaceSchedule.
	Kind              string
	ScheduleName      string
	ScheduleNamespace string
	MetricLabel       string
	Config            *lightsoutv1alpha1.LastCallConfig
	Status            *lightsoutv1alpha1.LastCallStatus
	// SecretNamespace is where the webhook Secret lives.
	SecretNamespace string
	// Timezone is spec.timezone. The notice shows its times in this zone and in UTC.
	Timezone string
	// Namespaces are the namespaces the downscale scales down.
	Namespaces    []string
	ScaleUp       bool
	NextDownscale time.Time
	Now           time.Time
}

// lastCallNotice is the content of a last call, before the format shapes it.
type lastCallNotice struct {
	Kind              string
	ScheduleName      string
	ScheduleNamespace string
	// Namespaces holds every namespace that goes down. The message lists at most
	// maxLastCallNamespaces of them.
	Namespaces    []string
	DownscaleTime time.Time
	// Location is the schedule's timezone, for the times people read.
	Location *time.Location
	// Command is the keep-on command for the listed namespaces.
	Command string
}

// lastCallDue reports whether the schedule must send a last call now. opensAt is when
// the last call window of the next downscale opens. It is zero when the reconcile has
// no reason to wait: spec.lastCall is empty, the schedule is down, or the call went out.
func lastCallDue(
	cfg *lightsoutv1alpha1.LastCallConfig,
	status *lightsoutv1alpha1.LastCallStatus,
	scaleUp bool,
	nextDownscale, now time.Time,
) (due bool, opensAt time.Time) {
	if cfg == nil || !scaleUp || !now.Before(nextDownscale) {
		return false, time.Time{}
	}
	// Status keeps whole seconds only.
	if status != nil && status.DownscaleTime.Unix() == nextDownscale.Unix() {
		return false, time.Time{}
	}
	opensAt = nextDownscale.Add(-cfg.Before.Duration)
	if now.Before(opensAt) {
		return false, opensAt
	}
	return true, time.Time{}
}

// lastCallRequeue shortens requeueAfter so that the reconcile runs when the last call
// window opens. A zero opensAt leaves requeueAfter as it is.
func lastCallRequeue(requeueAfter time.Duration, opensAt, now time.Time) time.Duration {
	if opensAt.IsZero() {
		return requeueAfter
	}
	return max(min(requeueAfter, opensAt.Sub(now)), time.Second)
}

// downscaleNamespaces returns the namespaces that the next downscale scales down. A
// namespace whose lights-on hold lasts past the downscale stays up, so it gets no notice.
func downscaleNamespaces(namespaces []string, holds map[string]hold, downscale time.Time) []string {
	result := make([]string, 0, len(namespaces))
	for _, ns := range namespaces {
		if h, ok := holds[ns]; ok && h.up && !h.until.Before(downscale) {
			continue
		}
		result = append(result, ns)
	}
	return result
}

// lastCall sends the last call of the next downscale when it is due. It returns the
// status to keep and when the last call window opens (see lastCallDue).
//
// A failure gives a Failed status, a Warning event and a metric, never an error. The
// schedule sends one last call for each downscale and does not retry.
func lastCall(ctx context.Context, c client.Client, recorder events.EventRecorder, in lastCallInput) (*lightsoutv1alpha1.LastCallStatus, time.Time) {
	due, opensAt := lastCallDue(in.Config, in.Status, in.ScaleUp, in.NextDownscale, in.Now)
	if !due {
		return in.Status, opensAt
	}
	logger := log.FromContext(ctx)
	if len(in.Namespaces) == 0 {
		logger.V(1).Info("Skipped last call", "reason", "no namespace goes down")
		return in.Status, time.Time{}
	}

	loc, err := time.LoadLocation(in.Timezone)
	if err != nil {
		loc = time.UTC
	}
	notice := lastCallNotice{
		Kind:              in.Kind,
		ScheduleName:      in.ScheduleName,
		ScheduleNamespace: in.ScheduleNamespace,
		Namespaces:        in.Namespaces,
		DownscaleTime:     in.NextDownscale,
		Location:          loc,
	}
	notice.Command = keepOnCommand(notice.listed(), in.NextDownscale.Add(constants.LastCallKeepOn))
	status := &lightsoutv1alpha1.LastCallStatus{
		DownscaleTime: metav1.NewTime(in.NextDownscale),
		SentTime:      metav1.NewTime(in.Now),
		Result:        lightsoutv1alpha1.LastCallResultSent,
	}

	err = sendLastCall(ctx, c, in.Config.Webhook, in.SecretNamespace, notice)
	if err != nil {
		status.Result = lightsoutv1alpha1.LastCallResultFailed
		status.Message = err.Error()
		logger.Info("Could not send last call", "err", err)
	} else {
		logger.Info("Sent last call", "namespaces", in.Namespaces, "nextDownscale", in.NextDownscale)
	}
	LastCallsTotal.WithLabelValues(in.MetricLabel, strings.ToLower(string(status.Result))).Inc()
	recordLastCallEvent(recorder, in.ScheduleObj, notice, err)
	return status, time.Time{}
}

// keepOnCommand returns the kubectl command that holds the namespaces up until until.
func keepOnCommand(namespaces []string, until time.Time) string {
	return fmt.Sprintf("kubectl annotate namespace %s %s=%s --overwrite",
		strings.Join(namespaces, " "), constants.LightsOnUntilAnnotation, until.UTC().Format(time.RFC3339))
}

// sendLastCall reads the receiver from the Secret and posts the notice to it.
func sendLastCall(ctx context.Context, c client.Client, webhook lightsoutv1alpha1.LastCallWebhook, secretNamespace string, notice lastCallNotice) error {
	body, err := lastCallBody(webhook, notice)
	if err != nil {
		return fmt.Errorf("encoding last call: %w", err)
	}
	slackBot := webhook.Format == lightsoutv1alpha1.LastCallFormatSlackBot
	var address, token string
	if slackBot {
		address = slackPostMessageURL
		token, err = lastCallSecretValue(ctx, c, webhook.SecretRef, secretNamespace, constants.LastCallTokenKey)
	} else {
		address, err = lastCallAddress(ctx, c, webhook.SecretRef, secretNamespace)
	}
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, constants.LastCallTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(body))
	if err != nil {
		return errors.New("building request: invalid webhook address")
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	// One request for each downscale, so the connection is not worth keeping.
	req.Close = true

	resp, err := lastCallHTTPClient.Do(req)
	if err != nil {
		// The URL often holds the receiver's token. Keep it out of status and events.
		if urlErr, ok := errors.AsType[*url.Error](err); ok {
			err = urlErr.Err
		}
		return fmt.Errorf("posting last call: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("posting last call: receiver answered %s", resp.Status)
	}
	if slackBot {
		return slackAPIError(answer)
	}
	return nil
}

// slackAPIError reads a chat.postMessage answer. Slack answers 200 also when the call
// fails, and puts the error code, such as not_in_channel, in the body.
func slackAPIError(answer []byte) error {
	var result struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(answer, &result); err != nil {
		return errors.New("posting last call: Slack answered with no JSON")
	}
	if !result.OK {
		return fmt.Errorf("posting last call: Slack answered %q", result.Error)
	}
	return nil
}

// lastCallSecretValue returns the value of key in the receiver's Secret.
func lastCallSecretValue(ctx context.Context, c client.Client, ref lightsoutv1alpha1.LastCallSecretRef, namespace, key string) (string, error) {
	if namespace == "" {
		return "", errors.New("reading webhook secret: secretRef.namespace is empty")
	}
	var secret corev1.Secret
	if err := c.Get(ctx, client.ObjectKey{Namespace: namespace, Name: ref.Name}, &secret); err != nil {
		return "", fmt.Errorf("reading webhook secret %q: %w", namespace+"/"+ref.Name, err)
	}
	value := strings.TrimSpace(string(secret.Data[key]))
	if value == "" {
		return "", fmt.Errorf("reading webhook secret %q: key %q is empty", namespace+"/"+ref.Name, key)
	}
	return value, nil
}

// lastCallAddress returns the webhook URL from the Secret. It accepts http and https only.
func lastCallAddress(ctx context.Context, c client.Client, ref lightsoutv1alpha1.LastCallSecretRef, namespace string) (string, error) {
	address, err := lastCallSecretValue(ctx, c, ref, namespace, constants.LastCallAddressKey)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(address)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("reading webhook secret %q: key %q holds no http or https URL", namespace+"/"+ref.Name, constants.LastCallAddressKey)
	}
	return address, nil
}

// lastCallTimeLayout is the time format people read in the notice.
const lastCallTimeLayout = "2006-01-02 15:04 MST"

// lastCallIcon is the police car light emoji at the start of the Slack and Teams headings.
const lastCallIcon = "\U0001F6A8"

// schedule returns the schedule name, prefixed with its namespace for a namespace schedule.
func (n lastCallNotice) schedule() string {
	if n.ScheduleNamespace != "" {
		return n.ScheduleNamespace + "/" + n.ScheduleName
	}
	return n.ScheduleName
}

// listed returns the namespaces that the message names: at most maxLastCallNamespaces.
func (n lastCallNotice) listed() []string {
	return n.Namespaces[:min(len(n.Namespaces), maxLastCallNamespaces)]
}

// unlisted returns how many namespaces the message leaves out.
func (n lastCallNotice) unlisted() int {
	return len(n.Namespaces) - len(n.listed())
}

// namespaceList joins the listed namespaces, each between quote marks, and adds how
// many it leaves out.
func (n lastCallNotice) namespaceList(quote string) string {
	list := quote + strings.Join(n.listed(), quote+", "+quote) + quote
	if more := n.unlisted(); more > 0 {
		list += fmt.Sprintf(" and %d more", more)
	}
	return list
}

// when formats t in the schedule's timezone, followed by the UTC time when the zone
// is not UTC, such as "2026-12-29 22:13 CET (2026-12-29 21:13 UTC)".
func (n lastCallNotice) when(t time.Time) string {
	loc := n.Location
	if loc == nil {
		loc = time.UTC
	}
	local := t.In(loc)
	if name, offset := local.Zone(); offset == 0 && name == "UTC" {
		return local.Format(lastCallTimeLayout)
	}
	return local.Format(lastCallTimeLayout) + " (" + t.UTC().Format(lastCallTimeLayout) + ")"
}

// headline returns the first line of the notice, such as "Last call: 3 namespaces go
// dark at 2026-12-29 20:13 UTC".
func (n lastCallNotice) headline() string {
	verb := "go"
	if len(n.Namespaces) == 1 {
		verb = "goes"
	}
	return fmt.Sprintf("Last call: %s %s dark at %s", namespaceCount(len(n.Namespaces)), verb, n.when(n.DownscaleTime))
}

// namespaceCount returns "1 namespace" or "N namespaces".
func namespaceCount(count int) string {
	if count == 1 {
		return "1 namespace"
	}
	return fmt.Sprintf("%d namespaces", count)
}

// keepOnLine returns the line above the keep-on command. When the message leaves
// namespaces out, the command covers the listed ones only, and the line says so.
func (n lastCallNotice) keepOnLine() string {
	them := "them"
	switch {
	case n.unlisted() > 0:
		them = fmt.Sprintf("the %d listed namespaces", len(n.listed()))
	case len(n.Namespaces) == 1:
		them = "it"
	}
	return fmt.Sprintf("To keep %s on until %s, run:", them, n.when(n.DownscaleTime.Add(constants.LastCallKeepOn)))
}

// lastCallBody shapes the notice for the receiver format.
func lastCallBody(webhook lightsoutv1alpha1.LastCallWebhook, n lastCallNotice) ([]byte, error) {
	switch webhook.Format {
	case lightsoutv1alpha1.LastCallFormatSlack:
		return json.Marshal(struct {
			Text string `json:"text"`
		}{Text: slackText(n)})
	case lightsoutv1alpha1.LastCallFormatSlackBot:
		return json.Marshal(struct {
			Channel string `json:"channel"`
			Text    string `json:"text"`
		}{Channel: webhook.Channel, Text: slackText(n)})
	case lightsoutv1alpha1.LastCallFormatTeams:
		return json.Marshal(teamsCard(n))
	default:
		return json.Marshal(genericNotice{
			Text:              n.headline() + ". " + n.keepOnLine() + " " + n.Command,
			Kind:              n.Kind,
			Schedule:          n.ScheduleName,
			ScheduleNamespace: n.ScheduleNamespace,
			Namespaces:        n.Namespaces,
			DownscaleTime:     n.DownscaleTime.UTC().Format(time.RFC3339),
			Command:           n.Command,
		})
	}
}

// slackText returns the notice in Slack mrkdwn.
func slackText(n lastCallNotice) string {
	return fmt.Sprintf(lastCallIcon+" *%s*\nSchedule: `%s` (%s)\nNamespaces: %s\n%s\n```%s```",
		n.headline(), n.schedule(), n.Kind, n.namespaceList("`"), n.keepOnLine(), n.Command)
}

// genericNotice is the body of the generic format.
type genericNotice struct {
	Text              string   `json:"text"`
	Kind              string   `json:"kind"`
	Schedule          string   `json:"schedule"`
	ScheduleNamespace string   `json:"scheduleNamespace,omitempty"`
	Namespaces        []string `json:"namespaces"`
	DownscaleTime     string   `json:"downscaleTime"`
	Command           string   `json:"command"`
}

// teamsMessage is a message with Adaptive Card attachments, the shape a Teams
// Workflows webhook accepts.
type teamsMessage struct {
	Type        string            `json:"type"`
	Attachments []teamsAttachment `json:"attachments"`
}

type teamsAttachment struct {
	ContentType string       `json:"contentType"`
	Content     adaptiveCard `json:"content"`
}

type adaptiveCard struct {
	Schema  string        `json:"$schema"`
	Type    string        `json:"type"`
	Version string        `json:"version"`
	Body    []cardElement `json:"body"`
}

// cardElement is a TextBlock or a FactSet. Each type ignores the fields of the other.
type cardElement struct {
	Type     string     `json:"type"`
	Text     string     `json:"text,omitempty"`
	Wrap     bool       `json:"wrap,omitempty"`
	Size     string     `json:"size,omitempty"`
	Weight   string     `json:"weight,omitempty"`
	FontType string     `json:"fontType,omitempty"`
	Facts    []cardFact `json:"facts,omitempty"`
}

type cardFact struct {
	Title string `json:"title"`
	Value string `json:"value"`
}

// textBlock returns a TextBlock that wraps text.
func textBlock(text string) cardElement {
	return cardElement{Type: "TextBlock", Text: text, Wrap: true}
}

// teamsCard returns the notice as a Teams message with one Adaptive Card.
func teamsCard(n lastCallNotice) teamsMessage {
	return teamsMessage{
		Type: "message",
		Attachments: []teamsAttachment{{
			ContentType: "application/vnd.microsoft.card.adaptive",
			Content: adaptiveCard{
				Schema:  "http://adaptivecards.io/schemas/adaptive-card.json",
				Type:    "AdaptiveCard",
				Version: "1.4",
				Body:    teamsCardBody(n),
			},
		}},
	}
}

// teamsCardBody returns the card content: a heading, the facts and the keep-on command.
func teamsCardBody(n lastCallNotice) []cardElement {
	heading := textBlock(lastCallIcon + " " + n.headline())
	heading.Size, heading.Weight = "Large", "Bolder"
	command := textBlock(n.Command)
	command.FontType = "Monospace"
	return []cardElement{
		heading,
		{Type: "FactSet", Facts: []cardFact{
			{Title: "Schedule", Value: n.schedule() + " (" + n.Kind + ")"},
			{Title: "Namespaces", Value: n.namespaceList("")},
			{Title: "Downscale", Value: n.when(n.DownscaleTime)},
		}},
		textBlock(n.keepOnLine()),
		command,
	}
}
