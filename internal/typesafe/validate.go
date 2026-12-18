package typesafe

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"mailbox-labeler/schemas"
)

type schemaSet struct {
	request  *jsonschema.Schema
	response *jsonschema.Schema
	state    *jsonschema.Schema
}

var (
	schemasOnce sync.Once
	compiled    schemaSet
	schemasErr  error
)

func loadSchemas() error {
	schemasOnce.Do(func() {
		compiler := jsonschema.NewCompiler()
		for _, name := range []string{
			"mailbox-labeler-state.v1.json",
			"systemone-request.v1.json",
			"systemone-response.v1.json",
		} {
			raw, err := schemas.FS.ReadFile(name)
			if err != nil {
				schemasErr = fmt.Errorf("read %s: %w", name, err)
				return
			}
			doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
			if err != nil {
				schemasErr = fmt.Errorf("parse %s: %w", name, err)
				return
			}
			id := "https://mailbox-labeler.dev/schemas/" + name
			if err := compiler.AddResource(id, doc); err != nil {
				schemasErr = fmt.Errorf("add %s: %w", name, err)
				return
			}
		}
		var err error
		if compiled.state, err = compiler.Compile("https://mailbox-labeler.dev/schemas/mailbox-labeler-state.v1.json"); err != nil {
			schemasErr = fmt.Errorf("compile state schema: %w", err)
			return
		}
		if compiled.request, err = compiler.Compile("https://mailbox-labeler.dev/schemas/systemone-request.v1.json"); err != nil {
			schemasErr = fmt.Errorf("compile request schema: %w", err)
			return
		}
		if compiled.response, err = compiler.Compile("https://mailbox-labeler.dev/schemas/systemone-response.v1.json"); err != nil {
			schemasErr = fmt.Errorf("compile response schema: %w", err)
			return
		}
	})
	return schemasErr
}

func ValidateRequest(req Request) error {
	if err := loadSchemas(); err != nil {
		return err
	}
	return validateJSON(compiled.request, req, "systemone request schema")
}

func ValidateResponseJSON(raw []byte) error {
	if err := loadSchemas(); err != nil {
		return err
	}
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	if err := compiled.response.Validate(doc); err != nil {
		return fmt.Errorf("systemone response schema: %w", err)
	}
	return nil
}

func ValidateState(state State) error {
	if err := loadSchemas(); err != nil {
		return err
	}
	return validateJSON(compiled.state, state, "mailbox-labeler state schema")
}

func validateJSON(schema *jsonschema.Schema, v any, label string) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return err
	}
	if err := schema.Validate(doc); err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	return nil
}
