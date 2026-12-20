package triggers

import (
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/trigger"
)

const resumeProposalSession v1alpha1.ResumeMode = "ProposalSession"

// tstate is everything the loop knows about one SRETrigger.
type tstate struct {
	name string
	uid  types.UID
	obj  *v1alpha1.SRETrigger
	spec v1alpha1.SRETriggerSpec
	mode v1alpha1.TriggerMode

	comp     *trigger.Compiled
	compErr  error
	selector labels.Selector
	inv      *trigger.InvalidError
	checked  bool
	active   bool

	res     Resource
	gen     int
	stop    func()
	synced  bool
	matched map[types.UID]*match
	members map[string]map[types.UID]struct{}
	pending int
	// awaiting are objects that arrived before their namespace's labels.
	// They hold back the sweep like pending matches.
	awaiting map[types.UID]*unstructured.Unstructured

	next time.Time

	counters counters
	status   statusState
}

func newState(obj *v1alpha1.SRETrigger) *tstate {
	return &tstate{
		name: obj.Name, uid: obj.UID, obj: obj, spec: obj.Spec, mode: normalMode(obj.Spec),
		matched: map[types.UID]*match{}, members: map[string]map[types.UID]struct{}{},
		awaiting: map[types.UID]*unstructured.Unstructured{},
		counters: counters{suppressed: map[trigger.Suppression]int64{}},
	}
}

// match is one object whose `when` holds.
type match struct {
	uid     types.UID
	obj     map[string]any
	subject *trigger.Subject
	picked  *trigger.Ref
	id      string
	// suppressed is the reason last counted for this object, so a fire held
	// back and retried every tick is counted once.
	suppressed trigger.Suppression
}

func selectorOf(s *v1alpha1.NamespaceSelector) (labels.Selector, error) {
	ls := &metav1.LabelSelector{MatchLabels: s.MatchLabels}
	for _, r := range s.MatchExpressions {
		ls.MatchExpressions = append(ls.MatchExpressions, metav1.LabelSelectorRequirement{
			Key: r.Key, Operator: metav1.LabelSelectorOperator(r.Operator), Values: r.Values,
		})
	}
	sel, err := metav1.LabelSelectorAsSelector(ls)
	if err != nil {
		return nil, &trigger.InvalidError{Reason: trigger.InvalidExpression, Message: "namespaceSelector: " + err.Error(), Err: err}
	}
	return sel, nil
}

func webhookPath(spec v1alpha1.SRETriggerSpec) string {
	if spec.Webhook == nil {
		return ""
	}
	return spec.Webhook.Path
}
