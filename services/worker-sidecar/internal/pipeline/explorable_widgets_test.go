package pipeline

import (
	"testing"

	"github.com/opengits/worker-sidecar/internal/armor"
	"github.com/stretchr/testify/assert"
)

func TestSanitizeExplorableWidgetBlocks(t *testing.T) {
	refs := []armor.ArmorFileRef{
		{Path: "src/sds.h"},
		{Path: "src/dict.c"},
	}

	tests := []struct {
		name           string
		input          string
		wantContains   []string
		wantNotContain []string
	}{
		{
			name: "valid memory-layout snaps basename sourceRef and strips trailing commas",
			input: "# SDS\n\n```memory-layout\n{\n  \"title\": \"sdshdr8 布局\",\n  \"fields\": [\n    {\"name\": \"len\", \"size\": 1, \"kind\": \"meta\", \"note\": \"长度\",},\n    {\"name\": \"buf[]\", \"size\": 8, \"kind\": \"payload\", \"pointer\": \"sds s\", \"note\": \"柔性数组\"}\n  ],\n  \"sourceRef\": {\"file\": \"sds.h\", \"symbol\": \"sdshdr8\"}\n}\n```\n",
			wantContains:   []string{"```memory-layout", `"file": "src/sds.h"`, `"pointer": "sds s"`},
			wantNotContain: []string{`"file": "sds.h"`},
		},
		{
			name: "valid state-stepper strips hallucinated sourceRef while keeping widget",
			input: "# Dict\n\n```state-stepper\n{\n  \"title\": \"渐进式 Rehash\",\n  \"frames\": [\n    {\"label\": \"开始\", \"summary\": \"分配 ht[1]\", \"states\": [{\"name\": \"rehashidx\", \"value\": \"0\"}], \"sourceRef\": {\"file\": \"src/ghost.c\"}},\n    {\"label\": \"完成\", \"summary\": \"切换 ht[0]\", \"states\": [{\"name\": \"rehashidx\", \"value\": \"-1\"}], \"sourceRef\": {\"file\": \"src/dict.c\"}}\n  ]\n}\n```\n",
			wantContains:   []string{"```state-stepper", `"file": "src/dict.c"`},
			wantNotContain: []string{"src/ghost.c"},
		},
		{
			name: "malformed tradeoff-matrix JSON is dropped cleanly without corrupting surrounding prose",
			input: "前置段落。\n\n```tradeoff-matrix\n{ broken json\n```\n\n后置段落。\n",
			wantContains:   []string{"前置段落。", "后置段落。"},
			wantNotContain: []string{"tradeoff-matrix", "broken json"},
		},
		{
			name: "schema-invalid memory-layout (zero size field) is dropped",
			input: "正文\n\n```memory-layout\n{\"title\":\"bad\",\"fields\":[{\"name\":\"x\",\"size\":0,\"note\":\"zero\"}]}\n```\n",
			wantContains:   []string{"正文"},
			wantNotContain: []string{"memory-layout"},
		},
		{
			name: "mislabeled json fence matching strict tradeoff-matrix schema is promoted and grounded",
			input: "总结。\n\n```json\n{\"title\":\"sds 权衡账本\",\"rows\":[{\"decision\":\"头部内嵌长度\",\"gain\":\"O(1) 长度\",\"cost\":\"须经 API 读写\",\"sourceRef\":{\"file\":\"sds.h\",\"symbol\":\"sdslen\"}},{\"decision\":\"多级头部\",\"gain\":\"省字节\",\"cost\":\"升级需迁移\"}]}\n```\n",
			wantContains:   []string{"```tradeoff-matrix", `"file": "src/sds.h"`, `"decision": "头部内嵌长度"`},
			wantNotContain: []string{"```json"},
		},
		{
			name: "ordinary json config fence is preserved verbatim",
			input: "配置。\n\n```json\n{\"name\":\"demo\",\"version\":\"1.0.0\",\"scripts\":{\"dev\":\"next dev\"}}\n```\n",
			wantContains:   []string{"```json", `"name":"demo"`},
			wantNotContain: []string{"tradeoff-matrix", "memory-layout", "state-stepper"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := SanitizeExplorableWidgetBlocks(tt.input, refs)
			for _, want := range tt.wantContains {
				assert.Contains(t, got, want)
			}
			for _, absent := range tt.wantNotContain {
				assert.NotContains(t, got, absent)
			}
		})
	}
}
