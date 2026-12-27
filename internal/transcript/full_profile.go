package transcript

import (
	"bytes"
	"encoding/json"
)

type matchingProfile interface {
	name() string
	allowsFullIndex() bool
	fullIdentity(record []byte, obj recordObject) (recordIdentity, error)
}

type productionMatchingProfile struct{}

func (productionMatchingProfile) name() string          { return "production" }
func (productionMatchingProfile) allowsFullIndex() bool { return false }
func (productionMatchingProfile) fullIdentity([]byte, recordObject) (recordIdentity, error) {
	return recordIdentity{}, ErrMatchingUnsupported
}

// syntheticCompositeProfile is package-internal by design. It is available to
// controlled fixtures, tests, and benchmarks, never ordinary production callers.
type syntheticCompositeProfile struct{}

func (syntheticCompositeProfile) name() string          { return "synthetic_composite" }
func (syntheticCompositeProfile) allowsFullIndex() bool { return true }
func (syntheticCompositeProfile) fullIdentity(record []byte, obj recordObject) (recordIdentity, error) {
	stepRaw, stepOK := rawField(record, obj, "step_index")
	sourceRaw, sourceOK := rawField(record, obj, "source")
	typeRaw, typeOK := rawField(record, obj, "type")
	if !stepOK || !sourceOK || !typeOK || bytes.Equal(stepRaw, []byte("null")) ||
		bytes.Equal(sourceRaw, []byte("null")) || bytes.Equal(typeRaw, []byte("null")) {
		return recordIdentity{}, ErrUnsupportedFieldType
	}
	var identity recordIdentity
	if json.Unmarshal(stepRaw, &identity.step) != nil || json.Unmarshal(sourceRaw, &identity.source) != nil ||
		json.Unmarshal(typeRaw, &identity.typeName) != nil {
		return recordIdentity{}, ErrUnsupportedFieldType
	}
	return identity, nil
}
