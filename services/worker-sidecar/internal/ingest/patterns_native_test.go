package ingest

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIsTestFile_RustAndConventionPatterns(t *testing.T) {
	p := DefaultPatterns()
	require.NotNil(t, p)

	tests := []struct {
		name string
		path string
		want bool
	}{
		{name: "rust module tests.rs", path: "codex-rs/core/src/session/tests.rs", want: true},
		{name: "root tests.rs", path: "tests.rs", want: true},
		{name: "rust underscore tests suffix", path: "codex-rs/core/src/connection_manager_tests.rs", want: true},
		{name: "rust hyphen tests suffix", path: "crates/runtime/foo-tests.rs", want: true},
		{name: "rust uppercase _Tests.rs", path: "crates/runtime/Manager_Tests.rs", want: true},
		{name: "nested spec.ts file", path: "src/auth/spec.ts", want: true},
		{name: "go unit test", path: "internal/service/handler_test.go", want: true},
		{name: "ts dot test", path: "src/app.test.tsx", want: true},
		{name: "production contexts.rs not false hit", path: "codex-rs/core/src/contexts.rs", want: false},
		{name: "production latest.rs not false hit", path: "codex-rs/core/src/latest.rs", want: false},
		{name: "production inspect.rs not false hit", path: "codex-rs/core/src/inspect.rs", want: false},
		{name: "evals/test.py preserves golden contract", path: "evals/test.py", want: false},
		{name: "production session.rs", path: "codex-rs/core/src/session.rs", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, p.IsTestFile(tt.path))
		})
	}
}
