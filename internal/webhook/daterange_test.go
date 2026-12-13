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

	lightsoutv1alpha1 "github.com/gjorgji-ts/lightsout/api/v1alpha1"
)

func dateRange(name, from, to string) lightsoutv1alpha1.DateRange {
	return lightsoutv1alpha1.DateRange{Name: name, From: from, To: to}
}

func TestValidateScheduleCore_DateRanges(t *testing.T) {
	tests := []struct {
		name      string
		lightsOff []lightsoutv1alpha1.DateRange
		lightsOn  []lightsoutv1alpha1.DateRange
		wantErr   string
	}{
		{
			name:      "valid ranges",
			lightsOff: []lightsoutv1alpha1.DateRange{dateRange("new-year", "2026-12-31T00:00:00", "2027-01-02T08:00:00")},
			lightsOn:  []lightsoutv1alpha1.DateRange{dateRange("release", "2026-11-30T00:00:00", "2026-12-05T00:00:00")},
		},
		{
			name:      "offset in from",
			lightsOff: []lightsoutv1alpha1.DateRange{dateRange("bad", "2026-12-31T00:00:00Z", "2027-01-02T08:00:00")},
			wantErr:   "spec.lightsOff[0].from",
		},
		{
			name:     "invalid date in to",
			lightsOn: []lightsoutv1alpha1.DateRange{dateRange("bad", "2026-12-31T00:00:00", "2027-13-02T08:00:00")},
			wantErr:  "spec.lightsOn[0].to",
		},
		{
			name:      "to before from",
			lightsOff: []lightsoutv1alpha1.DateRange{dateRange("back", "2027-01-02T00:00:00", "2026-12-31T00:00:00")},
			wantErr:   "must be after from",
		},
		{
			name:      "to equals from",
			lightsOff: []lightsoutv1alpha1.DateRange{dateRange("empty", "2027-01-02T00:00:00", "2027-01-02T00:00:00")},
			wantErr:   "must be after from",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			core := &lightsoutv1alpha1.LightsOutScheduleCore{
				Upscale: "0 8 * * *", Downscale: "0 20 * * *", Timezone: "UTC",
				LightsOff: tt.lightsOff, LightsOn: tt.lightsOn,
			}
			err := ValidateScheduleCore(core)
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

func TestDateRangeWarnings(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name      string
		lightsOff []lightsoutv1alpha1.DateRange
		lightsOn  []lightsoutv1alpha1.DateRange
		want      []string
	}{
		{
			name:      "no overlap, all in the future",
			lightsOff: []lightsoutv1alpha1.DateRange{dateRange("a", "2026-12-20T00:00:00", "2026-12-21T00:00:00")},
			lightsOn:  []lightsoutv1alpha1.DateRange{dateRange("b", "2026-12-21T00:00:00", "2026-12-22T00:00:00")},
		},
		{
			name: "overlap in same list",
			lightsOff: []lightsoutv1alpha1.DateRange{
				dateRange("a", "2026-12-20T00:00:00", "2026-12-22T00:00:00"),
				dateRange("b", "2026-12-21T00:00:00", "2026-12-23T00:00:00"),
			},
			want: []string{`spec.lightsOff ranges "a" and "b" overlap`},
		},
		{
			name:      "lightsOn inside lightsOff",
			lightsOff: []lightsoutv1alpha1.DateRange{dateRange("holiday", "2026-12-20T00:00:00", "2026-12-30T00:00:00")},
			lightsOn:  []lightsoutv1alpha1.DateRange{dateRange("hotfix", "2026-12-22T00:00:00", "2026-12-23T00:00:00")},
			want:      []string{`spec.lightsOn range "hotfix" overlaps spec.lightsOff range "holiday"`},
		},
		{
			name:     "ended range",
			lightsOn: []lightsoutv1alpha1.DateRange{dateRange("old", "2026-11-30T00:00:00", "2026-12-05T00:00:00")},
			want:     []string{`spec.lightsOn range "old" ended at 2026-12-05T00:00:00 and has no effect`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			core := &lightsoutv1alpha1.LightsOutScheduleCore{Timezone: "UTC", LightsOff: tt.lightsOff, LightsOn: tt.lightsOn}
			got := dateRangeWarnings(core, now)
			if len(got) != len(tt.want) {
				t.Fatalf("dateRangeWarnings() returned %q, want %d warnings", got, len(tt.want))
			}
			for i, want := range tt.want {
				if !strings.HasPrefix(got[i], want) {
					t.Errorf("dateRangeWarnings()[%d] = %q, want prefix %q", i, got[i], want)
				}
			}
		})
	}
}
