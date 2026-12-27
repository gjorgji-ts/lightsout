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

	lightsoutv1alpha1 "github.com/gjorgji-ts/lightsout/api/v1alpha1"
)

func TestValidateScheduleCore_Shifts(t *testing.T) {
	weekdays := lightsoutv1alpha1.Shift{Name: "weekdays", Upscale: "0 8 * * 1-5", Downscale: "0 20 * * 1-5"}
	tests := []struct {
		name    string
		core    lightsoutv1alpha1.LightsOutScheduleCore
		wantErr string
	}{
		{
			name: "valid shifts",
			core: lightsoutv1alpha1.LightsOutScheduleCore{Shifts: []lightsoutv1alpha1.Shift{
				weekdays, {Name: "saturday", Upscale: "0 10 * * 6", Downscale: "0 14 * * 6"},
			}},
		},
		{
			name: "shifts and top-level pair",
			core: lightsoutv1alpha1.LightsOutScheduleCore{
				Upscale: "0 8 * * *", Downscale: "0 20 * * *", Shifts: []lightsoutv1alpha1.Shift{weekdays},
			},
			wantErr: "spec.shifts: Forbidden",
		},
		{
			name:    "neither shifts nor top-level pair",
			core:    lightsoutv1alpha1.LightsOutScheduleCore{},
			wantErr: "spec.upscale: Required",
		},
		{
			name:    "top-level downscale without upscale",
			core:    lightsoutv1alpha1.LightsOutScheduleCore{Downscale: "0 20 * * *"},
			wantErr: "spec.upscale: Required",
		},
		{
			name: "invalid shift cron names its path",
			core: lightsoutv1alpha1.LightsOutScheduleCore{Shifts: []lightsoutv1alpha1.Shift{
				weekdays, {Name: "bad", Upscale: "0 10 * * 6", Downscale: "not a cron"},
			}},
			wantErr: "spec.shifts[1].downscale",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.core.Timezone = "UTC"
			err := ValidateScheduleCore(&tt.core)
			if tt.wantErr == "" {
				if err != nil {
					t.Errorf("ValidateScheduleCore() returned %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("ValidateScheduleCore() returned %v, want error with %q", err, tt.wantErr)
			}
		})
	}
}
