package http

import (
	"fmt"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/apus-run/spine/v3/encoding"
	"github.com/apus-run/spine/v3/encoding/form"
)

type rejectingFormCodec struct{ encoding.Codec }

func (rejectingFormCodec) Unmarshal(data []byte, _ any) error {
	return fmt.Errorf("rejected form %q", data)
}

func TestRegisteredFormCodecForHTTPBinding(t *testing.T) {
	saved := encoding.GetCodec(form.Name)
	t.Cleanup(func() { encoding.RegisterCodec(saved) })
	encoding.RegisterCodec(rejectingFormCodec{saved})
	target := new(wrapperspb.StringValue)
	r := httptest.NewRequest("POST", "/items/42?query=a+b", strings.NewReader("body=x"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r = r.WithContext(WithVars(r.Context(), url.Values{"id": {"42"}}))
	for _, tc := range []struct {
		input string
		err   error
	}{
		{"query=a+b", DefaultRequestQuery(r, target)},
		{"id=42", DefaultRequestVars(r, target)},
		{"id=42", BindPathVar(target, "id", "42")},
		{"body=x&query=a+b", bindForm(r, target)},
		{"", DefaultRequestQuery(httptest.NewRequest("GET", "/", nil), target)},
	} {
		if tc.err == nil || !strings.Contains(tc.err.Error(), fmt.Sprintf("rejected form %q", tc.input)) {
			t.Errorf("input %q: %v", tc.input, tc.err)
		}
	}
}
