package modeltrace

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol/wirejson"
)

// TestRewriteAPIKeyAdditionalModelsRejectsAmbiguousJSON verifies that tool
// model redirection rewrites canonical tool models while rejecting duplicate
// or case-variant JSON keys without partially mutating the body.
func TestRewriteAPIKeyAdditionalModelsRejectsAmbiguousJSON(t *testing.T) {
	mapping := map[string]string{"alias-img": "gpt-image-2"}
	clean := []byte(`{"model":"gpt-5.4","tools":[{"type":"image_generation","model":"alias-img"}]}`)
	rewritten, err := RewriteAPIKeyAdditionalModels(clean, mapping)
	require.NoError(t, err)
	require.Contains(t, string(rewritten), `"gpt-image-2"`)

	for _, raw := range []string{
		`{"model":"gpt-5.4","tools":[{"type":"image_generation","model":"alias-img","model":"other"}]}`,
		`{"model":"gpt-5.4","tools":[{"type":"image_generation","model":"alias-img","Model":"other"}]}`,
	} {
		out, err := RewriteAPIKeyAdditionalModels([]byte(raw), mapping)
		require.Error(t, err, raw)
		require.Equal(t, raw, string(out))
	}
}

// TestRewriteAPIKeyAdditionalModelsValidatesEveryBody verifies that
// HTTP redirects leave unmatched models intact and keep validation active.
// Malformed JSON passes to endpoint parsing while non-object JSON fails here.
func TestRewriteAPIKeyAdditionalModelsValidatesEveryBody(t *testing.T) {
	mapping := map[string]string{"other": "target"}
	ctx := context.Background()

	unchanged := []byte(`{"model":"gpt-5","input":"hi"}`)
	require.NoError(t, wirejson.ValidateRequestObject(unchanged))

	out, err := RewriteAPIKeyAdditionalModelsContext(ctx, unchanged, mapping)
	require.NoError(t, err)
	require.Same(t, &unchanged[0], &out[0])

	malformed := []byte(`{"model":"gpt-5",`)
	outMalformed, err := RewriteAPIKeyAdditionalModelsContext(ctx, malformed, mapping)
	require.NoError(t, err)
	require.Equal(t, string(malformed), string(outMalformed))

	arrayJSON := []byte(`[]`)
	outArray, err := RewriteAPIKeyAdditionalModelsContext(ctx, arrayJSON, mapping)
	require.ErrorIs(t, err, wirejson.ErrRequestJSONMustBeObject)
	require.Equal(t, string(arrayJSON), string(outArray))
}
