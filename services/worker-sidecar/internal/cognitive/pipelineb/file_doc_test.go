package pipelineb

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// Heads of real redis/redis@unstable sources: one title-first banner, one licence-first banner whose last sentence
// ("Portions of this file are available under BSD3 terms ...") no licence keyword list can enumerate.
const redisServerHead = `/*
 * Copyright (c) 2009-Present, Redis Ltd.
 * All rights reserved.
 *
 * Copyright (c) 2024-present, Valkey contributors.
 * All rights reserved.
 *
 * Licensed under your choice of (a) the Redis Source Available License 2.0
 * (RSALv2); or (b) the Server Side Public License v1 (SSPLv1); or (c) the
 * GNU Affero General Public License v3 (AGPLv3).
 *
 * Portions of this file are available under BSD3 terms; see REDISCONTRIBUTIONS for more information.
 */

#include "server.h"
#include "monotonic.h"
`

const redisSdsHead = `/* SDSLib 2.0 -- A C dynamic strings library
 *
 * Copyright (c) 2006-Present, Redis Ltd.
 * All rights reserved.
 *
 * Copyright (c) 2024-present, Valkey contributors.
 * All rights reserved.
 *
 * Licensed under your choice of (a) the Redis Source Available License 2.0
 * (RSALv2); or (b) the Server Side Public License v1 (SSPLv1); or (c) the
 * GNU Affero General Public License v3 (AGPLv3).
 */

#include <stdio.h>
#include "sds.h"
`

func TestExtractLeadingFileDoc(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want string
	}{
		{name: "redis server.c licence-first banner yields no doc", src: redisServerHead, want: ""},
		{name: "redis sds.c keeps the title paragraph only", src: redisSdsHead, want: "SDSLib 2.0 -- A C dynamic strings library"},
		{
			name: "title paragraph then licence paragraphs in the same block",
			src:  "/* Redis Object implementation.\n *\n * Copyright (c) 2009-2012, Salvatore Sanfilippo\n * All rights reserved.\n */\n#include \"server.h\"\n",
			want: "Redis Object implementation.",
		},
		{
			name: "title after licence paragraphs in the same block is part of the banner",
			src:  "/* Copyright (c) 2020 Example Corp.\n * SPDX-License-Identifier: BSD-3-Clause\n *\n * SDSLib 2.0 -- A C dynamic strings library\n */\n#ifndef __SDS_H\n#define __SDS_H\n",
			want: "",
		},
		{
			name: "Apache-2.0 banner then a separate doc block",
			src:  "/*\n * Copyright 2024 Acme Inc.\n *\n * Licensed under the Apache License, Version 2.0 (the \"License\");\n * you may not use this file except in compliance with the License.\n * You may obtain a copy of the License at\n *\n *     http://www.apache.org/licenses/LICENSE-2.0\n *\n * Unless required by applicable law or agreed to in writing, software\n * distributed under the License is distributed on an \"AS IS\" BASIS,\n * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.\n * See the License for the specific language governing permissions and\n * limitations under the License.\n */\n\n/** Queue that persists jobs to disk. */\nexport class Queue {}\n",
			want: "Queue that persists jobs to disk.",
		},
		{
			name: "Apache-2.0 banner without a doc yields nothing",
			src:  "/*\n * Copyright 2024 Acme Inc.\n *\n * Licensed under the Apache License, Version 2.0 (the \"License\");\n *\n *     http://www.apache.org/licenses/LICENSE-2.0\n *\n * Unless required by applicable law or agreed to in writing, software\n * distributed under the License is distributed on an \"AS IS\" BASIS.\n * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND.\n */\npackage acme\n",
			want: "",
		},
		{
			name: "MIT block banner then a line-comment doc",
			src:  "/**\n * MIT License\n *\n * Copyright (c) 2024 X\n *\n * Permission is hereby granted, free of charge, to any person obtaining a copy\n * of this software and associated documentation files (the \"Software\"), to deal\n * in the Software without restriction.\n */\n\n// Cache with TTL eviction.\nclass Cache {}\n",
			want: "Cache with TTL eviction.",
		},
		{
			name: "BSD banner, include guard, then doc",
			src:  "/*\n * Copyright (c) 2012, Foo Corp\n * All rights reserved.\n *\n * Redistribution and use in source and binary forms, with or without\n * modification, are permitted provided that the following conditions are met:\n *\n * THIS SOFTWARE IS PROVIDED BY THE COPYRIGHT HOLDERS \"AS IS\" AND ANY\n * EXPRESS OR IMPLIED WARRANTIES, INCLUDING, BUT NOT LIMITED TO, THE IMPLIED\n * WARRANTIES OF MERCHANTABILITY AND FITNESS FOR A PARTICULAR PURPOSE ARE\n * DISCLAIMED.\n */\n\n#ifndef FOO_H\n#define FOO_H\n\n/* Hash table with open addressing. */\nstruct ht;\n",
			want: "Hash table with open addressing.",
		},
		{
			name: "line-comment banner then doc",
			src:  "// Copyright (c) 2024 X\n// SPDX-License-Identifier: MIT\n\n// Watches filesystem events and emits deltas.\nclass Watcher {}\n",
			want: "Watches filesystem events and emits deltas.",
		},
		{
			name: "doc first, licence second keeps the doc",
			src:  "/* Queue that persists jobs to disk.\n *\n * Copyright (c) 2024 Acme Inc.\n */\nexport class Queue {}\n",
			want: "Queue that persists jobs to disk.",
		},
		{
			name: "includes before the doc block are transparent",
			src:  "#include <stdio.h>\n#include <stdlib.h>\n\n/* A growable byte buffer. */\ntypedef struct buf buf;\n",
			want: "A growable byte buffer.",
		},
		{
			name: "preprocessor branch directives are transparent",
			src:  "#ifndef FOO_H\n#define FOO_H\n#else\n#error foo.h included twice\n#endif\n\n/* Buffer pool. */\nstruct pool;\n",
			want: "Buffer pool.",
		},
		{
			name: "python coding pragma then module docstring",
			src:  "#!/usr/bin/env python3\n# -*- coding: utf-8 -*-\n\"\"\"Module for parsing config files.\n\nSupports YAML and TOML.\n\"\"\"\nimport os\n",
			want: "Module for parsing config files.",
		},
		{
			name: "ruby frozen literal pragma then class doc",
			src:  "# frozen_string_literal: true\n\n# Watches filesystem events and emits deltas.\nclass Watcher\nend\n",
			want: "Watches filesystem events and emits deltas.",
		},
		{
			name: "typescript checker pragma then doc comment",
			src:  "// @ts-check\n/* eslint-disable no-console */\n\n// Utilities for queueing retryable jobs.\nexport const queue = [];\n",
			want: "Utilities for queueing retryable jobs.",
		},
		{
			name: "rust inner doc comment",
			src:  "//! Crate-level docs for the allocator.\n//! Second line about allocation strategy.\n#![allow(dead_code)]\npub fn alloc() {}\n",
			want: "Crate-level docs for the allocator. Second line about allocation strategy.",
		},
		{
			name: "shell shebang then comment",
			src:  "#!/bin/bash\n# Cleanup stale workspaces older than 7 days.\nset -e\n",
			want: "Cleanup stale workspaces older than 7 days.",
		},
		{
			name: "go package doc after the package clause is out of reach",
			src:  "// Copyright 2024 X\n\npackage foo\n",
			want: "",
		},
		{
			name: "prose hash comment mentioning error handling stays a comment",
			src:  "# error handling helpers for the ingest pipeline\n# tried in order\nimport x\n",
			want: "error handling helpers for the ingest pipeline tried in order",
		},
		{
			name: "doc is clipped to the rune cap",
			src:  "/* " + strings.Repeat("说明", 80) + " */\nint x;\n",
			want: strings.Repeat("说明", 59) + "说…",
		},
		{
			name: "bare BSD redistribution notice without Copyright keyword is dropped",
			src:  "/*\n * Redistribution and use in source and binary forms, with or without\n * modification, are permitted provided that the following conditions are met:\n */\nint x;\n",
			want: "",
		},
		{
			name: "license keyword on line 3 of first paragraph drops the whole banner",
			src:  "/* Acme Networking Stack\n * https://acme.example.com\n * Copyright 2024 Acme Corp\n */\nint x;\n",
			want: "",
		},
		{
			name: "CJK and © licence notices are dropped",
			src:  "// © 2024 某公司 版权所有\n\n// 核心任务调度器。\npackage sched\n",
			want: "核心任务调度器。",
		},
		{
			name: "multi-line eslint-disable block is skipped cleanly to reach real doc",
			src:  "/* eslint-disable\n * no-console\n * @typescript-eslint/no-explicit-any\n */\n\n// Stream session coordinator.\nexport class StreamSession {}\n",
			want: "Stream session coordinator.",
		},
		{
			name: "use client directive is transparent before doc comment",
			src:  "'use client';\n\n// Interactive import wizard workbench.\nexport function Workbench() {}\n",
			want: "Interactive import wizard workbench.",
		},
		{
			name: "Rust outer attribute and C# nullable directive are not extracted as FileDoc",
			src:  "#[cfg(test)]\nfn test_it() {}\n",
			want: "",
		},
		{name: "empty content", src: "", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, extractLeadingFileDoc(tt.src))
		})
	}

	t.Run("non-hash languages ignore unknown hash directives", func(t *testing.T) {
		assert.Equal(t, "", extractLeadingFileDoc("#nullable enable\nnamespace Demo {}\n", "src/App.cs"))
		assert.Equal(t, "", extractLeadingFileDoc("#  ifndef DEMO_H\n#  define DEMO_H\n", "include/demo.h"))
		assert.Equal(t, "Shell cleanup script.", extractLeadingFileDoc("#!/bin/sh\n# Shell cleanup script.\nset -e\n", "scripts/clean.sh"))
	})
}
