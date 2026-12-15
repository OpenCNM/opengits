package cognitive

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestIsGeneratedCodeArtifact_TableDriven(t *testing.T) {
	tests := []struct {
		name string
		path string
		want bool
	}{
		{name: "flutter slang generated locale", path: "app/lib/gen/strings_ar.g.dart", want: true},
		{name: "flutter freezed model", path: "app/lib/model/device.freezed.dart", want: true},
		{name: "flutter mockito mocks", path: "app/test/service.mocks.dart", want: true},
		{name: "flutter auto_route generated", path: "app/lib/router/app_router.gr.dart", want: true},
		{name: "protobuf go", path: "pkg/api/v1/service.pb.go", want: true},
		{name: "go codegen suffix", path: "internal/schema/ent_gen.go", want: true},
		{name: "csharp generated", path: "src/App/MainWindow.g.cs", want: true},
		{name: "python protobuf", path: "proto/messages_pb2.py", want: true},
		{name: "minified js", path: "web/assets/app.min.js", want: true},
		{name: "handwritten dart source", path: "app/lib/provider/network/server/server_utils.dart", want: false},
		{name: "handwritten dart config", path: "app/lib/config/init.dart", want: false},
		{name: "handwritten go source", path: "raft.go", want: false},
		{name: "handwritten rust source", path: "codex-rs/core/src/session/session.rs", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, IsGeneratedCodeArtifact(tt.path))
		})
	}
}
