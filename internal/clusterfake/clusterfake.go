// Package clusterfake backs the collector and agent scenarios with an
// in-memory control plane: the write path runs for real, only the API server is
// a fake dynamic client. It stands in for the former envtest acceptance
// harness, so the NODE-AC/NODE-TC scenarios run as unit tests without a
// kube-apiserver or etcd.
//
// The one behaviour a bare fake client lacks is server-side apply creating an
// object: a real API server creates on the first apply of a missing object,
// the fake returns not found. installSSA teaches the fake that rule, so a
// collector round writes the fact object the way production does.
package clusterfake

import (
	"context"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/tsic404/kosd/api"
	"github.com/tsic404/kosd/api/v1beta1"
	"github.com/tsic404/kosd/pkg/write"
)

// gvr is the one resource kos-node writes: the NodeDevice of its own host.
var gvr = schema.GroupVersionResource{
	Group:    api.Group,
	Version:  v1beta1.GroupVersion.Version,
	Resource: "nodedevices",
}

// New returns a write.Writer over an empty in-memory cluster and the fake
// dynamic client behind it. Reads go through the writer; a scenario lists
// through the client to build the device view.
func New() (*write.Writer, *dynamicfake.FakeDynamicClient) {
	fake := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		gvr: "NodeDeviceList",
	})
	installSSA(fake)
	writer := &write.Writer{
		Dynamic: fake,
		Resources: map[schema.GroupKind]string{
			{Group: api.Group, Kind: "NodeDevice"}: gvr.Resource,
		},
	}
	return writer, fake
}

// installSSA teaches the fake the create-on-first-apply rule a real API server
// follows. Later applies of the same object merge the document: the collector
// owns the whole spec, so the applied spec replaces the stored one while the
// metadata keys other writers set are kept.
func installSSA(fake *dynamicfake.FakeDynamicClient) {
	fake.PrependReactor("patch", gvr.Resource, func(action clienttesting.Action) (bool, runtime.Object, error) {
		patch, ok := action.(clienttesting.PatchAction)
		if !ok || patch.GetPatchType() != types.ApplyPatchType {
			return false, nil, nil
		}
		applied := &unstructured.Unstructured{}
		if err := runtime.DecodeInto(unstructured.UnstructuredJSONScheme, patch.GetPatch(), applied); err != nil {
			return true, nil, err
		}
		// Read and write through the tracker, not the client: a client call
		// here would re-enter this reactor and recurse.
		tracker := fake.Tracker()
		namespace := patch.GetNamespace()
		stored, err := tracker.Get(gvr, namespace, patch.GetName(), metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			applied.SetNamespace(namespace)
			return true, applied, tracker.Create(gvr, applied, namespace)
		}
		if err != nil {
			return true, nil, err
		}
		current := stored.(*unstructured.Unstructured)
		merged := mergeApply(current, applied)
		return true, merged, tracker.Update(gvr, merged, namespace)
	})
}

// mergeApply folds one applied document into the stored object. The collector
// writes the whole spec, so the stored spec becomes the applied one; labels are
// a union, which keeps a validity marker a validator wrote while the collector
// re-applies only its own managed-by key.
func mergeApply(current, applied *unstructured.Unstructured) *unstructured.Unstructured {
	merged := current.DeepCopy()
	if spec, found := applied.Object["spec"]; found {
		merged.Object["spec"] = spec
	}
	labels := merged.GetLabels()
	if labels == nil {
		labels = map[string]string{}
	}
	for key, value := range applied.GetLabels() {
		labels[key] = value
	}
	merged.SetLabels(labels)
	return merged
}

// List returns every stored NodeDevice as the pointers BuildView reads.
func List(fake *dynamicfake.FakeDynamicClient) ([]*unstructured.Unstructured, error) {
	list, err := fake.Resource(gvr).List(context.Background(), metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	items := make([]*unstructured.Unstructured, 0, len(list.Items))
	for index := range list.Items {
		items = append(items, &list.Items[index])
	}
	return items, nil
}

// Get reads one stored NodeDevice through the writer.
func Get(writer *write.Writer, name string) (*unstructured.Unstructured, error) {
	return writer.Get(context.Background(), write.Ref{
		Group:   api.Group,
		Version: v1beta1.GroupVersion.Version,
		Kind:    "NodeDevice",
		Name:    name,
	})
}
