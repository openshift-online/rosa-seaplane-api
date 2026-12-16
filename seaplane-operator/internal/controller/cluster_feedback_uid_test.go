package controller

import (
	"context"
	"errors"
	"testing"

	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func TestFeedbackRetryChecksClusterUID(t *testing.T) {
	for _, tc := range []struct {
		name    string
		replace bool
	}{
		{"replacement under the same name", true},
		{"conflict on the same cluster", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			original := newExampleCluster("example", exampleChannel, "13")
			original.Status = api.ClusterStatus{}
			db := exampleClient(t, original).(client.WithWatch)
			updates := 0
			c := interceptor.NewClient(db, interceptor.Funcs{
				SubResourceUpdate: func(ctx context.Context, inner client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
					updates++
					if updates > 1 {
						return inner.SubResource(sub).Update(ctx, obj, opts...)
					}
					if tc.replace {
						if err := inner.Delete(ctx, original); err != nil {
							t.Fatal(err)
						}
						replacement := original.DeepCopy()
						replacement.UID = "replacement"
						replacement.ResourceVersion = ""
						if err := inner.Create(ctx, replacement); err != nil {
							t.Fatal(err)
						}
					}
					return apierrors.NewConflict(schema.GroupResource{Resource: "clusters"}, original.Name, errors.New("concurrent update"))
				},
			})
			feedback := completedFeedback(t, 1, exampleRelease("13"))
			r := ClusterReconciler{Client: c, Dynamo: &fakeDynamo{readStatus: feedback}}
			r.updateStatusFromDynamo(ctx, original, "", "original-read", nil)

			var got api.Cluster
			if err := db.Get(ctx, client.ObjectKeyFromObject(original), &got); err != nil {
				t.Fatal(err)
			}
			if tc.replace {
				if got.UID != "replacement" || updates != 1 || got.Status.Version != "" || got.Status.CompletedRelease != nil || len(got.Status.Conditions) != 0 {
					t.Fatalf("old feedback reached UID %s after %d writes, version=%q completion=%+v", got.UID, updates, got.Status.Version, got.Status.CompletedRelease)
				}
				return
			}
			if got.UID != original.UID || updates != 2 || got.Status.Version != "4.20.13" || got.Status.CompletedRelease == nil || !got.Status.CompletedRelease.Healthy {
				t.Fatalf("same-UID retry failed after %d writes, status=%+v", updates, got.Status)
			}
		})
	}
}
