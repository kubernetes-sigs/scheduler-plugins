/*
Copyright 2023 The Kubernetes Authors.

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

package validation

import (
	"fmt"
	"strconv"
	"time"

	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apimachinery/pkg/util/validation/field"
	schedconfig "k8s.io/kubernetes/pkg/scheduler/apis/config"

	"sigs.k8s.io/scheduler-plugins/apis/config"
)

var (
	supportNodeResourcesMode sets.Set[string]
	validScoringStrategy     sets.Set[string]
	validPreemptionMode      sets.Set[string]
	validTopologyDataPolicy  sets.Set[string]
)

func init() {
	supportNodeResourcesMode = sets.New[string](
		string(config.Least),
		string(config.Most),
	)

	validScoringStrategy = sets.New[string](
		string(config.MostAllocated),
		string(config.BalancedAllocation),
		string(config.LeastAllocated),
		string(config.LeastNUMANodes),
	)

	validPreemptionMode = sets.New[string](
		string(config.PreemptionDisabled),
		string(config.PreemptionEnabled),
	)

	validTopologyDataPolicy = sets.New[string](
		string(config.TopologyDataPolicyAllow),
		string(config.TopologyDataPolicyReject),
	)
}

func ValidateNodeResourceTopologyMatchArgs(path *field.Path, args *config.NodeResourceTopologyMatchArgs) error {
	var allErrs field.ErrorList
	scoringStrategyTypePath := path.Child("scoringStrategy.type")
	if err := validateScoringStrategyType(args.ScoringStrategy.Type, scoringStrategyTypePath); err != nil {
		allErrs = append(allErrs, err)
	}
	if args.MissingTopologyDataPolicy != nil {
		if !validTopologyDataPolicy.Has(string(*args.MissingTopologyDataPolicy)) {
			allErrs = append(allErrs, field.Invalid(
				path.Child("missingTopologyDataPolicy"),
				*args.MissingTopologyDataPolicy,
				"invalid TopologyDataPolicy",
			))
		}
	}

	if args.PreemptionMode != nil {
		preemptionModePath := path.Child("preemptionMode")
		if err := validatePreemptionMode(*args.PreemptionMode, preemptionModePath); err != nil {
			allErrs = append(allErrs, err)
		}
	}

	return allErrs.ToAggregate()
}

func validateScoringStrategyType(scoringStrategy config.ScoringStrategyType, path *field.Path) *field.Error {
	if !validScoringStrategy.Has(string(scoringStrategy)) {
		return field.Invalid(path, scoringStrategy, "invalid ScoringStrategyType")
	}
	return nil
}

func validatePreemptionMode(mode config.PreemptionMode, path *field.Path) *field.Error {
	if !validPreemptionMode.Has(string(mode)) {
		return field.Invalid(path, mode, "invalid PreemptionMode")
	}
	return nil
}

func validateResources(resources []schedconfig.ResourceSpec, p *field.Path) field.ErrorList {
	var allErrs field.ErrorList
	for i, resource := range resources {
		if resource.Weight <= 0 {
			msg := fmt.Sprintf("resource weight of %v should be a positive value, got :%v", resource.Name, resource.Weight)
			allErrs = append(allErrs, field.Invalid(p.Index(i).Child("weight"), resource.Weight, msg))
		}
	}
	return allErrs
}

func validateNodeResourcesModeType(mode config.ModeType, path *field.Path) *field.Error {
	if !supportNodeResourcesMode.Has(string(mode)) {
		return field.Invalid(path, mode, "invalid support ModeType")
	}
	return nil
}

func ValidateNodeResourcesAllocatableArgs(args *config.NodeResourcesAllocatableArgs, path *field.Path) error {
	var allErrs field.ErrorList
	if args.Resources != nil {
		allErrs = append(allErrs, validateResources(args.Resources, path.Child("resources"))...)
	}
	if err := validateNodeResourcesModeType(args.Mode, path.Child("mode")); err != nil {
		allErrs = append(allErrs, err)
	}
	if len(allErrs) == 0 {
		return nil
	}
	return allErrs.ToAggregate()
}

func ValidateCoschedulingArgs(args *config.CoschedulingArgs, _ *field.Path) error {
	var allErrs field.ErrorList
	if args.PermitWaitingTimeSeconds < 0 {
		allErrs = append(allErrs, field.Invalid(field.NewPath("permitWaitingTimeSeconds"),
			args.PermitWaitingTimeSeconds, "must be greater than 0"))
	}
	if args.PodGroupBackoffSeconds < 0 {
		allErrs = append(allErrs, field.Invalid(field.NewPath("podGroupBackoffSeconds"),
			args.PodGroupBackoffSeconds, "must be greater than 0"))
	}
	if args.PodGroupRejectPercentage < 0 || args.PodGroupRejectPercentage > 100 {
		allErrs = append(allErrs, field.Invalid(field.NewPath("podGroupRejectPercentage"),
			args.PodGroupRejectPercentage, "must be between 0 and 100"))
	}
	if len(allErrs) == 0 {
		return nil
	}
	return allErrs.ToAggregate()
}

func ValidateNodeMetadataArgs(args *config.NodeMetadataArgs, path *field.Path) error {
	var allErrs field.ErrorList

	// Validate MetadataKey is not empty
	if args.MetadataKey == "" {
		allErrs = append(allErrs, field.Invalid(field.NewPath("metadataKey"),
			args.MetadataKey, "metadataKey cannot be empty"))
	}

	// Validate MetadataSource
	if args.MetadataSource != config.MetadataSourceLabel && args.MetadataSource != config.MetadataSourceAnnotation {
		allErrs = append(allErrs, field.Invalid(field.NewPath("metadataSource"),
			args.MetadataSource, "metadataSource must be either \"Label\" or \"Annotation\""))
	}

	// Validate MetadataType
	if args.MetadataType != config.MetadataTypeNumber && args.MetadataType != config.MetadataTypeTimestamp {
		allErrs = append(allErrs, field.Invalid(field.NewPath("metadataType"),
			args.MetadataType, "metadataType must be either \"Number\" or \"Timestamp\""))
	}

	// Validate ScoringStrategy
	validStrategies := sets.New[string](
		string(config.ScoringStrategyHighest),
		string(config.ScoringStrategyLowest),
		string(config.ScoringStrategyNewest),
		string(config.ScoringStrategyOldest),
	)
	if !validStrategies.Has(string(args.ScoringStrategy)) {
		allErrs = append(allErrs, field.Invalid(field.NewPath("scoringStrategy"),
			args.ScoringStrategy, "scoringStrategy must be one of \"Highest\", \"Lowest\", \"Newest\", or \"Oldest\""))
	}

	// Validate compatibility between MetadataType and ScoringStrategy
	if args.MetadataType == config.MetadataTypeNumber {
		if args.ScoringStrategy == config.ScoringStrategyNewest || args.ScoringStrategy == config.ScoringStrategyOldest {
			allErrs = append(allErrs, field.Invalid(field.NewPath("scoringStrategy"),
				args.ScoringStrategy, "scoringStrategy \"Newest\" and \"Oldest\" are only valid for metadataType \"Timestamp\""))
		}
	}

	if args.MetadataType == config.MetadataTypeTimestamp {
		if args.ScoringStrategy == config.ScoringStrategyHighest || args.ScoringStrategy == config.ScoringStrategyLowest {
			allErrs = append(allErrs, field.Invalid(field.NewPath("scoringStrategy"),
				args.ScoringStrategy, "scoringStrategy \"Highest\" and \"Lowest\" are only valid for metadataType \"Number\""))
		}
		if args.TimestampFormat != "" {
			if err := validateTimestampFormat(args.TimestampFormat); err != nil {
				allErrs = append(allErrs, field.Invalid(field.NewPath("timestampFormat"),
					args.TimestampFormat, fmt.Sprintf("timestampFormat must be a valid Go time layout: %v", err)))
			}
		}
	}

	if args.DefaultValue != "" {
		switch args.MetadataType {
		case config.MetadataTypeNumber:
			if _, err := strconv.ParseFloat(args.DefaultValue, 64); err != nil {
				allErrs = append(allErrs, field.Invalid(field.NewPath("defaultValue"),
					args.DefaultValue, "defaultValue must be a valid number when metadataType is \"Number\""))
			}
		case config.MetadataTypeTimestamp:
			format := args.TimestampFormat
			if format == "" {
				format = time.RFC3339
			}
			if _, err := time.Parse(format, args.DefaultValue); err != nil {
				allErrs = append(allErrs, field.Invalid(field.NewPath("defaultValue"),
					args.DefaultValue, "defaultValue must match timestampFormat when metadataType is \"Timestamp\""))
			}
		}
	}

	if len(allErrs) == 0 {
		return nil
	}
	return allErrs.ToAggregate()
}

func validateTimestampFormat(format string) error {
	sample := time.Date(2026, time.August, 29, 13, 14, 15, 123456789, time.UTC)
	parsed, err := time.Parse(format, sample.Format(format))
	if err != nil {
		return err
	}

	// Go permits a layout made entirely of literal text. Such a layout cannot
	// represent a timestamp and usually signals a non-Go layout such as
	// "YYYY-MM-DD".
	if parsed.Year() != sample.Year() &&
		parsed.Month() != sample.Month() &&
		parsed.Day() != sample.Day() &&
		parsed.Hour() != sample.Hour() &&
		parsed.Minute() != sample.Minute() &&
		parsed.Second() != sample.Second() &&
		parsed.Nanosecond() != sample.Nanosecond() {
		return fmt.Errorf("must contain at least one Go reference time component")
	}

	return nil
}
