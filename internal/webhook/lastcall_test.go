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

package webhook

import (
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	lightsoutv1alpha1 "github.com/gjorgji-ts/lightsout/api/v1alpha1"
	"github.com/gjorgji-ts/lightsout/internal/constants"
)

func TestValidateLastCall(t *testing.T) {
	lastCall := func(before time.Duration, secretNamespace string) *lightsoutv1alpha1.LastCallConfig {
		return &lightsoutv1alpha1.LastCallConfig{
			Before: metav1.Duration{Duration: before},
			Webhook: lightsoutv1alpha1.LastCallWebhook{
				SecretRef: lightsoutv1alpha1.LastCallSecretRef{Name: "hook", Namespace: secretNamespace},
			},
		}
	}
	tests := []struct {
		name          string
		cfg           *lightsoutv1alpha1.LastCallConfig
		clusterScoped bool
		wantErr       string
	}{
		{name: "cluster schedule with secret namespace", cfg: lastCall(15*time.Minute, "ops"), clusterScoped: true},
		{name: "namespace schedule without secret namespace", cfg: lastCall(15*time.Minute, "")},
		{name: "zero before", cfg: lastCall(0, "ops"), clusterScoped: true, wantErr: "spec.lastCall.before: Invalid"},
		{name: "before over 24h", cfg: lastCall(25*time.Hour, "ops"), clusterScoped: true, wantErr: "spec.lastCall.before: Invalid"},
		{name: "cluster schedule without secret namespace", cfg: lastCall(time.Hour, ""), clusterScoped: true, wantErr: "spec.lastCall.webhook.secretRef.namespace: Required"},
		{name: "namespace schedule with another namespace", cfg: lastCall(time.Hour, "ops"), wantErr: "spec.lastCall.webhook.secretRef.namespace: Forbidden"},
		{name: "namespace schedule with operator namespace", cfg: lastCall(time.Hour, "lightsout-system")},
		{name: "slack-bot with channel", cfg: withChannel(lastCall(time.Hour, ""), lightsoutv1alpha1.LastCallFormatSlackBot, "#platform")},
		{name: "slack-bot without channel", cfg: withChannel(lastCall(time.Hour, ""), lightsoutv1alpha1.LastCallFormatSlackBot, ""), wantErr: "spec.lastCall.webhook.channel: Required"},
		{name: "channel on slack format", cfg: withChannel(lastCall(time.Hour, ""), lightsoutv1alpha1.LastCallFormatSlack, "#platform"), wantErr: "spec.lastCall.webhook.channel: Forbidden"},
	}
	t.Setenv(constants.PodNamespaceEnv, "lightsout-system")
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			core := lightsoutv1alpha1.LightsOutScheduleCore{Upscale: "0 8 * * *", Downscale: "0 20 * * *", Timezone: "UTC", LastCall: tt.cfg}
			var err error
			if tt.clusterScoped {
				err = ValidateScheduleSpec(&lightsoutv1alpha1.LightsOutSchedule{Spec: lightsoutv1alpha1.LightsOutScheduleSpec{
					LightsOutScheduleCore: core, Namespaces: []string{"dev"},
				}})
			} else {
				err = validateNamespaceScheduleSpec(&lightsoutv1alpha1.LightsOutNamespaceSchedule{Spec: lightsoutv1alpha1.LightsOutNamespaceScheduleSpec{
					LightsOutScheduleCore: core,
				}})
			}
			if tt.wantErr == "" {
				if err != nil {
					t.Errorf("validate returned %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("validate returned %v, want an error with %q", err, tt.wantErr)
			}
		})
	}
}

func withChannel(cfg *lightsoutv1alpha1.LastCallConfig, format lightsoutv1alpha1.LastCallFormat, channel string) *lightsoutv1alpha1.LastCallConfig {
	cfg.Webhook.Format = format
	cfg.Webhook.Channel = channel
	return cfg
}
