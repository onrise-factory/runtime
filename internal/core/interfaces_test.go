package core

import (
	"reflect"
	"strings"
	"testing"
)

func TestStepInput_NoCredentialField(t *testing.T) {
	forbidden := []string{"key", "token", "secret", "credential"}

	typ := reflect.TypeOf(StepInput{})
	for i := 0; i < typ.NumField(); i++ {
		name := strings.ToLower(typ.Field(i).Name)
		for _, bad := range forbidden {
			if strings.Contains(name, bad) {
				t.Errorf("StepInput field %q looks like a credential field (matches %q)", typ.Field(i).Name, bad)
			}
		}
	}
}
