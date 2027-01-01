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
	"fmt"

	"k8s.io/apimachinery/pkg/util/validation/field"

	lightsoutv1alpha1 "github.com/gjorgji-ts/lightsout/api/v1alpha1"
	"github.com/gjorgji-ts/lightsout/internal/constants"
)

var lastCallPath = field.NewPath("spec", "lastCall")

// validateLastCall checks spec.lastCall.before and spec.lastCall.webhook.channel. A
// zero or negative before would send the notice at the downscale itself, which tells
// nobody anything in time. Only the slack-bot format posts to a channel it names.
func validateLastCall(cfg *lightsoutv1alpha1.LastCallConfig) field.ErrorList {
	if cfg == nil {
		return nil
	}
	var errs field.ErrorList
	before := cfg.Before.Duration
	if before <= 0 || before > constants.LastCallMaxBefore {
		errs = append(errs, field.Invalid(lastCallPath.Child("before"), cfg.Before.Duration.String(),
			"must be more than 0 and at most "+constants.LastCallMaxBefore.String()))
	}
	channel := lastCallPath.Child("webhook", "channel")
	slackBot := cfg.Webhook.Format == lightsoutv1alpha1.LastCallFormatSlackBot
	switch {
	case slackBot && cfg.Webhook.Channel == "":
		errs = append(errs, field.Required(channel, "the slack-bot format posts to this channel"))
	case !slackBot && cfg.Webhook.Channel != "":
		errs = append(errs, field.Forbidden(channel, "only the slack-bot format posts to a channel"))
	}
	return errs
}

// validateLastCallSecretNamespace checks spec.lastCall.webhook.secretRef.namespace. A
// LightsOutSchedule has no namespace of its own, so it must name one. A
// LightsOutNamespaceSchedule may name only operatorNamespace, where the cluster admin
// keeps the shared Secrets. Its owner thus cannot use a Secret of another team.
func validateLastCallSecretNamespace(cfg *lightsoutv1alpha1.LastCallConfig, clusterScoped bool, operatorNamespace string) field.ErrorList {
	if cfg == nil {
		return nil
	}
	path := lastCallPath.Child("webhook", "secretRef", "namespace")
	ns := cfg.Webhook.SecretRef.Namespace
	switch {
	case clusterScoped && ns == "":
		return field.ErrorList{field.Required(path, "a LightsOutSchedule must name the namespace of the Secret")}
	case !clusterScoped && ns != "" && ns != operatorNamespace:
		return field.ErrorList{field.Forbidden(path, fmt.Sprintf(
			"a LightsOutNamespaceSchedule reads the Secret from its own namespace or from the operator namespace %q", operatorNamespace))}
	}
	return nil
}
