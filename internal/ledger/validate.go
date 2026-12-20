package ledger

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"sync"

	csfsschema "github.com/csfs-dev/csfs"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
)

// evidenceSchemaURL is the $id the csfs module's embedded schema
// registers itself under (schema/evidence-0.1.schema.json's "$id").
const evidenceSchemaURL = "https://csfs.dev/schema/evidence-0.1.schema.json"

var (
	statementSchemaOnce sync.Once
	statementSchema     *jsonschema.Schema
	statementSchemaErr  error
)

// compiledStatementSchema compiles $defs/statement from the csfs module's
// own embedded schema FS, once per process. The csfs module's equivalent
// (validator.getValidator("statement")) is unexported, and its exported
// entry points only validate a fully signed envelope already on disk, not
// a bare pre-signature Statement in memory.
func compiledStatementSchema() (*jsonschema.Schema, error) {
	statementSchemaOnce.Do(func() {
		data, err := csfsschema.FS.ReadFile("schema/evidence-0.1.schema.json")
		if err != nil {
			statementSchemaErr = fmt.Errorf("ledger: read embedded evidence schema: %w", err)
			return
		}
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
		if err != nil {
			statementSchemaErr = fmt.Errorf("ledger: unmarshal embedded evidence schema: %w", err)
			return
		}
		c := jsonschema.NewCompiler()
		if err := c.AddResource(evidenceSchemaURL, doc); err != nil {
			statementSchemaErr = fmt.Errorf("ledger: register embedded evidence schema: %w", err)
			return
		}
		sch, err := c.Compile(evidenceSchemaURL + "#/$defs/statement")
		if err != nil {
			statementSchemaErr = fmt.Errorf("ledger: compile $defs/statement: %w", err)
			return
		}
		statementSchema = sch
	})
	return statementSchema, statementSchemaErr
}

// validateStatement marshals stmt with encoding/json (the same canonical
// bytes Sign later signs), re-decodes it into an any tree the same way
// the csfs module's own validator does, and validates that tree against
// the compiled $defs/statement schema.
func validateStatement(stmt Statement) error {
	data, err := json.Marshal(stmt)
	if err != nil {
		return fmt.Errorf("ledger: marshal statement: %w", err)
	}
	return validateStatementJSON(data)
}

// validateStatementJSON validates already-marshaled Statement JSON bytes
// against the compiled $defs/statement schema. It exists separately from
// validateStatement so tests can exercise schema rejection against a
// hand-built or hand-mutated JSON tree, not only one Build produced.
func validateStatementJSON(data []byte) error {
	sch, err := compiledStatementSchema()
	if err != nil {
		return err
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("ledger: unmarshal statement: %w", err)
	}
	if verr := sch.Validate(doc); verr != nil {
		ve, ok := verr.(*jsonschema.ValidationError)
		if !ok {
			return verr
		}
		leaf := deepestCause(ve)
		return &ValidationError{
			Pointer: ajvInstancePath(leaf.InstanceLocation),
			Err:     fmt.Errorf("%v", leaf.ErrorKind),
		}
	}
	return nil
}

// transparentKinds are *jsonschema.ValidationError wrapper nodes with no
// keyword of their own: the compiled-schema-failed wrapper, a plain
// oneOf/anyOf branch group, and a $ref traversal marker. deepestCause
// never returns one of these; it always returns a concrete, leaf keyword
// failure, mirroring the csfs module's own ajv-parity error walk
// (validator/mapping.go).
var transparentKinds = map[reflect.Type]bool{
	reflect.TypeOf(&kind.Schema{}):    true,
	reflect.TypeOf(&kind.Group{}):     true,
	reflect.TypeOf(&kind.Reference{}): true,
}

// deepestCause walks ve's whole Causes tree, collects every leaf node
// whose ErrorKind is not one of transparentKinds, and returns the one
// whose instance path sorts first lexicographically. A single removed
// required field or a single wrong-type value produces exactly one such
// leaf; an input invalid in more than one place at once (for example, a
// commit value that fails both the subject digest's lowercase-only
// pattern and changeRefs.commit's own pattern) can produce several —
// jsonschema/v6 does not order Causes deterministically across runs
// (object properties are validated by walking a Go map), so picking by
// sorted path, rather than "the first one found", keeps the reported
// Pointer the same from run to run.
func deepestCause(ve *jsonschema.ValidationError) *jsonschema.ValidationError {
	var leaves []*jsonschema.ValidationError
	collectLeaves(ve, &leaves)
	if len(leaves) == 0 {
		return ve
	}
	best := leaves[0]
	bestPath := ajvInstancePath(best.InstanceLocation)
	for _, leaf := range leaves[1:] {
		if path := ajvInstancePath(leaf.InstanceLocation); path < bestPath {
			best, bestPath = leaf, path
		}
	}
	return best
}

func collectLeaves(ve *jsonschema.ValidationError, out *[]*jsonschema.ValidationError) {
	if !transparentKinds[reflect.TypeOf(ve.ErrorKind)] {
		*out = append(*out, ve)
		return
	}
	for _, cause := range ve.Causes {
		collectLeaves(cause, out)
	}
}

// ajvInstancePath renders a *jsonschema.ValidationError's InstanceLocation
// in ajv's instancePath form: "" for the document root, otherwise "/"
// plus every segment joined by "/" — the same convention the csfs
// module's own unexported ajvInstancePath (validator/mapping.go) uses.
func ajvInstancePath(loc []string) string {
	if len(loc) == 0 {
		return ""
	}
	return "/" + strings.Join(loc, "/")
}
