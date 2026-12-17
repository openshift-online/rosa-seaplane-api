package controller

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/dynamo"
)

const ConditionSynced = "Synced"

// DesireStatusEntry identifies a single desire to check.
type DesireStatusEntry struct {
	DocID            string
	Resource         string
	Name             string
	DesireUpdateTime time.Time
}

// CheckApplyDesireStatuses queries GetApplyDesireStatus for each entry and
// returns an aggregate Synced condition reflecting whether kube-applier has
// successfully applied all desires.
func CheckApplyDesireStatuses(
	ctx context.Context,
	dc dynamo.DesireClient,
	statusPrefix string,
	entries []DesireStatusEntry,
	generation int64,
) metav1.Condition {
	condition, _ := checkApplyDesireStatuses(ctx, dc, statusPrefix, entries, generation)
	return condition
}

func checkApplyDesireStatuses(ctx context.Context, dc dynamo.DesireClient, statusPrefix string, entries []DesireStatusEntry, generation int64) (metav1.Condition, int64) {
	total := len(entries)

	type result struct {
		status *dynamo.ApplyDesireStatus
		err    error
	}
	results := make([]result, total)
	var wg sync.WaitGroup
	for i, e := range entries {
		wg.Add(1)
		go func(idx int, docID string) {
			defer wg.Done()
			s, err := dc.GetApplyDesireStatus(ctx, statusPrefix, docID)
			results[idx] = result{status: s, err: err}
		}(i, e.DocID)
	}
	wg.Wait()

	synced := 0
	var appliedHostedGeneration int64
	var failedMessages []string
	for i, e := range entries {
		r := results[i]
		if r.err != nil {
			if !errors.Is(r.err, dynamo.ErrNotFound) {
				failedMessages = append(failedMessages, fmt.Sprintf("%s/%s: %v", e.Resource, e.Name, r.err))
			}
			continue
		}

		if !e.DesireUpdateTime.IsZero() && r.status.ObservedDesireUpdateTime.Before(e.DesireUpdateTime) {
			continue
		}

		cond := meta.FindStatusCondition(r.status.Conditions, dynamo.DesireConditionSuccessful)
		if cond == nil {
			continue
		}

		if cond.Status == metav1.ConditionTrue {
			synced++
			if e.Resource == "hostedclusters" && !e.DesireUpdateTime.IsZero() {
				appliedHostedGeneration = r.status.AppliedResourceGeneration
			}
		} else {
			if cond.Message != "" {
				failedMessages = append(failedMessages, fmt.Sprintf("%s/%s: %s: %s", e.Resource, e.Name, cond.Reason, cond.Message))
			} else {
				failedMessages = append(failedMessages, fmt.Sprintf("%s/%s: %s", e.Resource, e.Name, cond.Reason))
			}
		}
	}

	switch {
	case len(failedMessages) > 0:
		return metav1.Condition{
			Type:               ConditionSynced,
			Status:             metav1.ConditionFalse,
			Reason:             "SyncFailed",
			Message:            fmt.Sprintf("%d/%d synced; failing: %s", synced, total, strings.Join(failedMessages, "; ")),
			ObservedGeneration: generation,
		}, appliedHostedGeneration
	case synced == total:
		return metav1.Condition{
			Type:               ConditionSynced,
			Status:             metav1.ConditionTrue,
			Reason:             "AllSynced",
			Message:            fmt.Sprintf("%d/%d desires applied successfully", synced, total),
			ObservedGeneration: generation,
		}, appliedHostedGeneration
	default:
		return metav1.Condition{
			Type:               ConditionSynced,
			Status:             metav1.ConditionFalse,
			Reason:             "AwaitingSync",
			Message:            fmt.Sprintf("%d/%d synced, waiting for kube-applier to process remaining desires", synced, total),
			ObservedGeneration: generation,
		}, appliedHostedGeneration
	}
}
