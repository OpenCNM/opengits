package treesitter

import (
	"context"
	"sort"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func boolVal(t *testing.T, ptr *bool) bool {
	t.Helper()
	require.NotNil(t, ptr, "expected AST Exported pointer to be populated")
	return *ptr
}

func TestAllEmbeddedScmCompileAndParse(t *testing.T) {
	ctx := context.Background()
	engine, err := NewEngine(ctx)
	require.NoError(t, err)
	defer engine.Close()

	langs := make([]string, 0, len(LanguageToCFunction))
	for lang := range LanguageToCFunction {
		langs = append(langs, lang)
	}
	sort.Strings(langs)

	for _, lang := range langs {
		t.Run(lang, func(t *testing.T) {
			res, err := engine.ParseAndExtract(ctx, lang, []byte("\n"))
			require.NoError(t, err, "embedded grammar + .scm query must compile and execute for %s", lang)
			require.NotNil(t, res)
		})
	}
}

func TestMultiLangImportsBindingsAndCallOperands(t *testing.T) {
	ctx := context.Background()
	engine, err := NewEngine(ctx)
	require.NoError(t, err)
	defer engine.Close()

	tests := []struct {
		name   string
		lang   string
		source string
		verify func(t *testing.T, res *ExtractionResult)
	}{
		{
			name: "java imports, bindings, wildcard, and call operands",
			lang: "java",
			source: `package com.app;
import java.util.List;
import static java.lang.Math.PI;
import com.app.util.*;
import com.app.service.UserService;

public class Main {
    public void run(UserService svc) {
        UserService.boot();
        svc.save();
        helper();
    }
}
`,
			verify: func(t *testing.T, res *ExtractionResult) {
				byMod := make(map[string]ImportMatch, len(res.Imports))
				for _, imp := range res.Imports {
					byMod[imp.Module] = imp
				}
				require.Contains(t, byMod, "java.util.List")
				assert.Equal(t, []string{"List"}, byMod["java.util.List"].Bindings)

				require.Contains(t, byMod, "java.lang.Math.PI")
				assert.Equal(t, []string{"PI"}, byMod["java.lang.Math.PI"].Bindings)

				require.Contains(t, byMod, "com.app.util")
				assert.True(t, byMod["com.app.util"].Dot)
				assert.Empty(t, byMod["com.app.util"].Bindings)

				require.Contains(t, byMod, "com.app.service.UserService")
				assert.Equal(t, []string{"UserService"}, byMod["com.app.service.UserService"].Bindings)

				calls := make(map[string]CallMatch)
				for _, c := range res.CallSites {
					calls[c.Name] = c
				}
				require.Contains(t, calls, "boot")
				assert.True(t, calls["boot"].IsSelector)
				assert.Equal(t, "UserService", calls["boot"].Qualifier)

				require.Contains(t, calls, "save")
				assert.True(t, calls["save"].IsSelector)
				assert.Equal(t, "svc", calls["save"].Qualifier)

				require.Contains(t, calls, "helper")
				assert.False(t, calls["helper"].IsSelector)
			},
		},
		{
			name: "cpp includes and qualified/member call operands",
			lang: "cpp",
			source: `#include <iostream>
#include "utils/helper.hpp"

void Service::run() {
    Helper::init();
    this->work();
    obj.call();
    free_fn();
}
`,
			verify: func(t *testing.T, res *ExtractionResult) {
				mods := make(map[string]bool)
				for _, imp := range res.Imports {
					mods[imp.Module] = true
				}
				assert.True(t, mods["iostream"])
				assert.True(t, mods["utils/helper.hpp"])

				calls := make(map[string]CallMatch)
				for _, c := range res.CallSites {
					calls[c.Name] = c
				}
				assert.True(t, calls["init"].IsSelector)
				assert.Equal(t, "Helper", calls["init"].Qualifier)
				assert.True(t, calls["work"].IsSelector)
				assert.Equal(t, "this", calls["work"].Qualifier)
				assert.True(t, calls["call"].IsSelector)
				assert.Equal(t, "obj", calls["call"].Qualifier)
				assert.False(t, calls["free_fn"].IsSelector)
			},
		},
		{
			name: "c includes and struct/ptr call operands",
			lang: "c",
			source: `#include <stdio.h>
#include "local/cfg.h"

void run(void) {
    ctx->dispatch();
    ops.exec();
    helper();
}
`,
			verify: func(t *testing.T, res *ExtractionResult) {
				mods := make(map[string]bool)
				for _, imp := range res.Imports {
					mods[imp.Module] = true
				}
				assert.True(t, mods["stdio.h"])
				assert.True(t, mods["local/cfg.h"])

				calls := make(map[string]CallMatch)
				for _, c := range res.CallSites {
					calls[c.Name] = c
				}
				assert.True(t, calls["dispatch"].IsSelector)
				assert.Equal(t, "ctx", calls["dispatch"].Qualifier)
				assert.True(t, calls["exec"].IsSelector)
				assert.Equal(t, "ops", calls["exec"].Qualifier)
				assert.False(t, calls["helper"].IsSelector)
			},
		},
		{
			name: "csharp using directives, aliases, and member call operands",
			lang: "csharp",
			source: `using System;
using System.Collections.Generic;
using Alias = Foo.Bar.Baz;

public class Worker {
    public void Run() {
        Helper.Start();
        svc.Process();
        Local();
    }
}
`,
			verify: func(t *testing.T, res *ExtractionResult) {
				byMod := make(map[string]ImportMatch)
				for _, imp := range res.Imports {
					byMod[imp.Module] = imp
				}
				require.Contains(t, byMod, "System")
				assert.Equal(t, []string{"System"}, byMod["System"].Bindings)

				require.Contains(t, byMod, "System.Collections.Generic")
				assert.Equal(t, []string{"Generic"}, byMod["System.Collections.Generic"].Bindings)

				require.Contains(t, byMod, "Foo.Bar.Baz")
				assert.Equal(t, []string{"Baz"}, byMod["Foo.Bar.Baz"].Bindings)
				assert.Equal(t, map[string]string{"Alias": "Baz"}, byMod["Foo.Bar.Baz"].Aliases)

				calls := make(map[string]CallMatch)
				for _, c := range res.CallSites {
					calls[c.Name] = c
				}
				assert.True(t, calls["Start"].IsSelector)
				assert.Equal(t, "Helper", calls["Start"].Qualifier)
				assert.True(t, calls["Process"].IsSelector)
				assert.Equal(t, "svc", calls["Process"].Qualifier)
				assert.False(t, calls["Local"].IsSelector)
			},
		},
		{
			name: "kotlin imports, aliases, wildcard, and navigation call operands",
			lang: "kotlin",
			source: `import java.io.File
import kotlinx.coroutines.*
import com.app.User as AppUser

class Runner {
    fun start() {
        UserRepo.find()
        svc.execute()
        localFn()
    }
}
`,
			verify: func(t *testing.T, res *ExtractionResult) {
				byMod := make(map[string]ImportMatch)
				for _, imp := range res.Imports {
					byMod[imp.Module] = imp
				}
				require.Contains(t, byMod, "java.io.File")
				assert.Equal(t, []string{"File"}, byMod["java.io.File"].Bindings)

				require.Contains(t, byMod, "kotlinx.coroutines")
				assert.True(t, byMod["kotlinx.coroutines"].Dot)

				require.Contains(t, byMod, "com.app.User")
				assert.Equal(t, []string{"User"}, byMod["com.app.User"].Bindings)
				assert.Equal(t, map[string]string{"AppUser": "User"}, byMod["com.app.User"].Aliases)

				calls := make(map[string]CallMatch)
				for _, c := range res.CallSites {
					calls[c.Name] = c
				}
				assert.True(t, calls["find"].IsSelector)
				assert.Equal(t, "UserRepo", calls["find"].Qualifier)
				assert.True(t, calls["execute"].IsSelector)
				assert.Equal(t, "svc", calls["execute"].Qualifier)
				assert.False(t, calls["localFn"].IsSelector)
			},
		},
		{
			name: "swift imports, bindings, and navigation call operands",
			lang: "swift",
			source: `import Foundation
import struct Foo.Bar

class AppRouter {
    func navigate() {
        router.handle()
        setup()
    }
}
`,
			verify: func(t *testing.T, res *ExtractionResult) {
				byMod := make(map[string]ImportMatch)
				for _, imp := range res.Imports {
					byMod[imp.Module] = imp
				}
				require.Contains(t, byMod, "Foundation")
				assert.Equal(t, []string{"Foundation"}, byMod["Foundation"].Bindings)
				require.Contains(t, byMod, "Foo.Bar")
				assert.Equal(t, []string{"Bar"}, byMod["Foo.Bar"].Bindings)

				calls := make(map[string]CallMatch)
				for _, c := range res.CallSites {
					calls[c.Name] = c
				}
				assert.True(t, calls["handle"].IsSelector)
				assert.Equal(t, "router", calls["handle"].Qualifier)
				assert.False(t, calls["setup"].IsSelector)
			},
		},
		{
			name: "ruby require imports excluded from calls, plus receiver call operands",
			lang: "ruby",
			source: `require 'sinatra'
require_relative 'config/db'
load 'helpers.rb'

class Parser
  def parse
    logger.info("ok")
    User.find(1)
    check_status()
  end
end
`,
			verify: func(t *testing.T, res *ExtractionResult) {
				mods := make(map[string]bool)
				for _, imp := range res.Imports {
					mods[imp.Module] = true
				}
				assert.True(t, mods["sinatra"])
				assert.True(t, mods["config/db"])
				assert.True(t, mods["helpers.rb"])

				calls := make(map[string]CallMatch)
				for _, c := range res.CallSites {
					calls[c.Name] = c
				}
				assert.NotContains(t, calls, "require")
				assert.NotContains(t, calls, "require_relative")
				assert.NotContains(t, calls, "load")

				assert.True(t, calls["info"].IsSelector)
				assert.Equal(t, "logger", calls["info"].Qualifier)
				assert.True(t, calls["find"].IsSelector)
				assert.Equal(t, "User", calls["find"].Qualifier)
				assert.False(t, calls["check_status"].IsSelector)
			},
		},
		{
			name: "php namespace use, group use, aliases, and scoped/member call operands",
			lang: "php",
			source: `<?php
use App\Models\User;
use App\Models\Order as OrderModel;
use App\Services\{AuthService, MailService as Mailer};

class Controller {
    public function handle() {
        $this->run();
        User::find(1);
        helper();
    }
}
`,
			verify: func(t *testing.T, res *ExtractionResult) {
				byMod := make(map[string]ImportMatch)
				for _, imp := range res.Imports {
					byMod[imp.Module] = imp
				}
				require.Contains(t, byMod, `App\Models\User`)
				assert.Equal(t, []string{"User"}, byMod[`App\Models\User`].Bindings)

				require.Contains(t, byMod, `App\Models\Order`)
				assert.Equal(t, []string{"Order"}, byMod[`App\Models\Order`].Bindings)
				assert.Equal(t, map[string]string{"OrderModel": "Order"}, byMod[`App\Models\Order`].Aliases)

				require.Contains(t, byMod, `App\Services\AuthService`)
				assert.Equal(t, []string{"AuthService"}, byMod[`App\Services\AuthService`].Bindings)

				require.Contains(t, byMod, `App\Services\MailService`)
				assert.Equal(t, []string{"MailService"}, byMod[`App\Services\MailService`].Bindings)
				assert.Equal(t, map[string]string{"Mailer": "MailService"}, byMod[`App\Services\MailService`].Aliases)

				calls := make(map[string]CallMatch)
				for _, c := range res.CallSites {
					calls[c.Name] = c
				}
				assert.True(t, calls["run"].IsSelector)
				assert.Equal(t, "this", calls["run"].Qualifier)
				assert.True(t, calls["find"].IsSelector)
				assert.Equal(t, "User", calls["find"].Qualifier)
				assert.False(t, calls["helper"].IsSelector)
			},
		},
		{
			name: "dart imports, show combinators, exports, and selector call operands without receiver false calls",
			lang: "dart",
			source: `import 'package:flutter/material.dart';
import 'models.dart' as models;
import 'a.dart' show Foo, Bar;
export 'src/models.dart';

void main() {
  client.get();
  print("hi");
}
`,
			verify: func(t *testing.T, res *ExtractionResult) {
				byMod := make(map[string]ImportMatch)
				for _, imp := range res.Imports {
					byMod[imp.Module] = imp
				}
				require.Contains(t, byMod, "package:flutter/material.dart")
				require.Contains(t, byMod, "models.dart")
				assert.Equal(t, map[string]string{"models": "*"}, byMod["models.dart"].Aliases)
				require.Contains(t, byMod, "a.dart")
				assert.ElementsMatch(t, []string{"Foo", "Bar"}, byMod["a.dart"].Bindings)
				require.Contains(t, byMod, "src/models.dart")

				calls := make(map[string]CallMatch)
				for _, c := range res.CallSites {
					calls[c.Name] = c
				}
				assert.NotContains(t, calls, "client", "receiver identifier must not emit spurious call")
				assert.True(t, calls["get"].IsSelector)
				assert.Equal(t, "client", calls["get"].Qualifier)
				assert.False(t, calls["print"].IsSelector)
			},
		},
		{
			name: "scala imports, selectors, wildcard, and call operands",
			lang: "scala",
			source: `import scala.collection.mutable.ListBuffer
import akka.actor._
import foo.{Bar, Baz => Qux}

object Main {
  def run(): Unit = {
    client.execute()
    println("hi")
  }
}
`,
			verify: func(t *testing.T, res *ExtractionResult) {
				byMod := make(map[string]ImportMatch)
				for _, imp := range res.Imports {
					byMod[imp.Module] = imp
				}
				require.Contains(t, byMod, "scala.collection.mutable.ListBuffer")
				assert.Equal(t, []string{"ListBuffer"}, byMod["scala.collection.mutable.ListBuffer"].Bindings)
				require.Contains(t, byMod, "akka.actor")
				assert.True(t, byMod["akka.actor"].Dot)
				require.Contains(t, byMod, "foo")
				assert.Contains(t, byMod["foo"].Bindings, "Bar")
				assert.Contains(t, byMod["foo"].Bindings, "Baz")
				assert.Equal(t, map[string]string{"Qux": "Baz"}, byMod["foo"].Aliases)

				calls := make(map[string]CallMatch)
				for _, c := range res.CallSites {
					calls[c.Name] = c
				}
				assert.True(t, calls["execute"].IsSelector)
				assert.Equal(t, "client", calls["execute"].Qualifier)
				assert.False(t, calls["println"].IsSelector)
			},
		},
		{
			name: "elixir predicates filter alias/import/use/require out of symbols and calls",
			lang: "elixir",
			source: `defmodule App.Worker do
  alias App.Repo
  alias App.Models.{User, Post}
  import Plug.Conn
  use GenServer
  require Logger

  def start(x) do
    IO.puts(x)
    execute(x)
  end

  defp hidden, do: :ok
end
`,
			verify: func(t *testing.T, res *ExtractionResult) {
				symNames := make(map[string]SymbolMatch)
				for _, s := range res.Symbols {
					symNames[s.Name] = s
				}
				require.Contains(t, symNames, "App.Worker")
				require.Contains(t, symNames, "start")
				require.Contains(t, symNames, "hidden")
				assert.True(t, boolVal(t, symNames["start"].Exported))
				assert.False(t, boolVal(t, symNames["hidden"].Exported))
				assert.NotContains(t, symNames, "App.Repo")
				assert.NotContains(t, symNames, "Plug.Conn")
				assert.NotContains(t, symNames, "GenServer")
				assert.NotContains(t, symNames, "Logger")

				byMod := make(map[string]ImportMatch)
				for _, imp := range res.Imports {
					byMod[imp.Module] = imp
				}
				require.Contains(t, byMod, "App.Repo")
				assert.Equal(t, []string{"Repo"}, byMod["App.Repo"].Bindings)
				require.Contains(t, byMod, "App.Models.User")
				assert.Equal(t, []string{"User"}, byMod["App.Models.User"].Bindings)
				require.Contains(t, byMod, "App.Models.Post")
				require.Contains(t, byMod, "Plug.Conn")
				require.Contains(t, byMod, "GenServer")
				require.Contains(t, byMod, "Logger")

				calls := make(map[string]CallMatch)
				for _, c := range res.CallSites {
					calls[c.Name] = c
				}
				assert.NotContains(t, calls, "defmodule")
				assert.NotContains(t, calls, "alias")
				assert.NotContains(t, calls, "import")
				assert.NotContains(t, calls, "use")
				assert.NotContains(t, calls, "require")
				assert.NotContains(t, calls, "def")
				assert.NotContains(t, calls, "defp")

				assert.True(t, calls["puts"].IsSelector)
				assert.Equal(t, "IO", calls["puts"].Qualifier)
				assert.False(t, calls["execute"].IsSelector)
			},
		},
		{
			name: "zig @import bindings and field_expression call operands",
			lang: "zig",
			source: `const std = @import("std");
const helper = @import("./helper.zig");

pub fn start() void {
    helper.init();
    localFn();
}
fn localFn() void {}
`,
			verify: func(t *testing.T, res *ExtractionResult) {
				byMod := make(map[string]ImportMatch)
				for _, imp := range res.Imports {
					byMod[imp.Module] = imp
				}
				require.Contains(t, byMod, "std")
				assert.Equal(t, []string{"std"}, byMod["std"].Bindings)
				require.Contains(t, byMod, "./helper.zig")
				assert.Equal(t, []string{"helper"}, byMod["./helper.zig"].Bindings)

				calls := make(map[string]CallMatch)
				for _, c := range res.CallSites {
					calls[c.Name] = c
				}
				assert.NotContains(t, calls, "helper")
				assert.True(t, calls["init"].IsSelector)
				assert.Equal(t, "helper", calls["init"].Qualifier)
				assert.False(t, calls["localFn"].IsSelector)
			},
		},
		{
			name: "lua require bindings and table/method call operands",
			lang: "lua",
			source: `local socket = require("socket")
local json = require 'cjson'

local function hidden() end
function Module.run()
  socket.connect()
  obj:send()
  hidden()
end
`,
			verify: func(t *testing.T, res *ExtractionResult) {
				byMod := make(map[string]ImportMatch)
				for _, imp := range res.Imports {
					byMod[imp.Module] = imp
				}
				require.Contains(t, byMod, "socket")
				assert.Equal(t, []string{"socket"}, byMod["socket"].Bindings)
				require.Contains(t, byMod, "cjson")
				assert.Equal(t, []string{"json"}, byMod["cjson"].Bindings)

				symMap := make(map[string]SymbolMatch)
				for _, s := range res.Symbols {
					symMap[s.Name] = s
				}
				assert.False(t, boolVal(t, symMap["hidden"].Exported))
				assert.True(t, boolVal(t, symMap["run"].Exported))

				calls := make(map[string]CallMatch)
				for _, c := range res.CallSites {
					calls[c.Name] = c
				}
				assert.NotContains(t, calls, "require")
				assert.True(t, calls["connect"].IsSelector)
				assert.Equal(t, "socket", calls["connect"].Qualifier)
				assert.True(t, calls["send"].IsSelector)
				assert.Equal(t, "obj", calls["send"].Qualifier)
				assert.False(t, calls["hidden"].IsSelector)
			},
		},
		{
			name: "clojure ns require, defn/defn-/defrecord, and qualified/free calls",
			lang: "clojure",
			source: `(ns app.core
  (:require [clojure.string :as str]
            [app.util :refer [parse]]))

(defrecord User [id name])
(defn- helper [] nil)
(defn start [x]
  (str/upper-case x)
  (parse x))
`,
			verify: func(t *testing.T, res *ExtractionResult) {
				assert.Equal(t, "app.core", res.PackageName)

				byMod := make(map[string]ImportMatch)
				for _, imp := range res.Imports {
					byMod[imp.Module] = imp
				}
				require.Contains(t, byMod, "clojure.string")
				assert.Equal(t, map[string]string{"str": "*"}, byMod["clojure.string"].Aliases)
				require.Contains(t, byMod, "app.util")
				assert.Contains(t, byMod["app.util"].Bindings, "parse")

				symMap := make(map[string]SymbolMatch)
				for _, s := range res.Symbols {
					symMap[s.Name] = s
				}
				require.Contains(t, symMap, "User")
				assert.Equal(t, "type", symMap["User"].Kind)
				assert.True(t, boolVal(t, symMap["User"].Exported))

				require.Contains(t, symMap, "helper")
				assert.False(t, boolVal(t, symMap["helper"].Exported))

				require.Contains(t, symMap, "start")
				assert.True(t, boolVal(t, symMap["start"].Exported))

				calls := make(map[string]CallMatch)
				for _, c := range res.CallSites {
					calls[c.Name] = c
				}
				assert.True(t, calls["upper-case"].IsSelector)
				assert.Equal(t, "str", calls["upper-case"].Qualifier)
				assert.False(t, calls["parse"].IsSelector)
			},
		},
		{
			name: "vue script setup ts symbols, imports, calls, and template component refs",
			lang: "vue",
			source: `<!-- FakeVueComment -->
<template>
  <UserCard :item="x" />
</template>
<script setup lang="ts">
import { ref } from 'vue';
import UserCard from './UserCard.vue';
import { formatName } from './utils';

export function mountApp(): void {
  const s = "FakeVueString";
  formatName("alice");
  ref(0);
}
</script>
`,
			verify: func(t *testing.T, res *ExtractionResult) {
				byMod := make(map[string]ImportMatch)
				for _, imp := range res.Imports {
					byMod[imp.Module] = imp
				}
				require.Contains(t, byMod, "vue")
				assert.Contains(t, byMod["vue"].Bindings, "ref")
				require.Contains(t, byMod, "./UserCard.vue")
				assert.Contains(t, byMod["./UserCard.vue"].Bindings, "UserCard")
				require.Contains(t, byMod, "./utils")
				assert.Contains(t, byMod["./utils"].Bindings, "formatName")

				symMap := make(map[string]SymbolMatch)
				for _, s := range res.Symbols {
					symMap[s.Name] = s
				}
				require.Contains(t, symMap, "mountApp")
				assert.Equal(t, 10, symMap["mountApp"].StartLine)
				assert.True(t, boolVal(t, symMap["mountApp"].Exported))

				calls := make(map[string]CallMatch)
				for _, c := range res.CallSites {
					calls[c.Name] = c
				}
				require.Contains(t, calls, "formatName")
				assert.Equal(t, 12, calls["formatName"].Line)

				assert.Contains(t, res.ReferencedConstants, "UserCard")
				assert.NotContains(t, res.ReferencedConstants, "FakeVueComment")
				assert.NotContains(t, res.ReferencedConstants, "FakeVueString")
			},
		},
		{
			name: "svelte ts script symbols, imports, calls, and component refs",
			lang: "svelte",
			source: `<!-- FakeSvelteComment -->
<script lang="ts">
import Header from './Header.svelte';
import { loadProfile } from './store';

export let userId: string;

export function initPage(): void {
  const s = "FakeSvelteString";
  loadProfile(userId);
}
</script>
<Header />
`,
			verify: func(t *testing.T, res *ExtractionResult) {
				byMod := make(map[string]ImportMatch)
				for _, imp := range res.Imports {
					byMod[imp.Module] = imp
				}
				require.Contains(t, byMod, "./Header.svelte")
				assert.Contains(t, byMod["./Header.svelte"].Bindings, "Header")
				require.Contains(t, byMod, "./store")
				assert.Contains(t, byMod["./store"].Bindings, "loadProfile")

				symMap := make(map[string]SymbolMatch)
				for _, s := range res.Symbols {
					symMap[s.Name] = s
				}
				require.Contains(t, symMap, "userId")
				assert.True(t, boolVal(t, symMap["userId"].Exported))
				require.Contains(t, symMap, "initPage")
				assert.Equal(t, 8, symMap["initPage"].StartLine)
				assert.True(t, boolVal(t, symMap["initPage"].Exported))

				calls := make(map[string]CallMatch)
				for _, c := range res.CallSites {
					calls[c.Name] = c
				}
				require.Contains(t, calls, "loadProfile")
				assert.Equal(t, 10, calls["loadProfile"].Line)

				assert.Contains(t, res.ReferencedConstants, "Header")
				assert.NotContains(t, res.ReferencedConstants, "FakeSvelteComment")
				assert.NotContains(t, res.ReferencedConstants, "FakeSvelteString")
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res, err := engine.ParseAndExtract(ctx, tc.lang, []byte(tc.source))
			require.NoError(t, err)
			require.NotNil(t, res)
			tc.verify(t, res)
		})
	}
}

func TestASTReferencedConstants_ExcludesCommentsAndStrings(t *testing.T) {
	ctx := context.Background()
	engine, err := NewEngine(ctx)
	require.NoError(t, err)
	defer engine.Close()

	tests := []struct {
		name      string
		lang      string
		source    string
		wantHave  []string
		wantNoRef []string
	}{
		{
			name: "typescript comments, plain strings, and template literal interpolation",
			lang: "tsx",
			source: `// FakeLineCommentType
/* FakeBlockCommentType */
const s1 = "FakeStringLiteralType";
const s2 = ` + "`FakeTemplateText ${RealInterpolatedType} MoreFakeText`" + `;
export function run(cfg: RealConfigType) {
  return RealReturnType.create(s1, s2, cfg);
}
`,
			wantHave:  []string{"RealInterpolatedType", "RealConfigType", "RealReturnType"},
			wantNoRef: []string{"FakeLineCommentType", "FakeBlockCommentType", "FakeStringLiteralType", "FakeTemplateText", "MoreFakeText"},
		},
		{
			name: "python comments, docstrings, f-strings, and real type annotations",
			lang: "python",
			source: `# FakePythonComment
"""
FakeDocstringClass
"""
def process(cfg: RealConfigModel):
    msg = "FakeStringToken"
    txt = f"FakeFStringPrefix {RealFormatConst}"
    return RealResultType(cfg, msg, txt)
`,
			wantHave:  []string{"RealConfigModel", "RealFormatConst", "RealResultType"},
			wantNoRef: []string{"FakePythonComment", "FakeDocstringClass", "FakeStringToken", "FakeFStringPrefix"},
		},
		{
			name: "go comments and raw/interpreted strings",
			lang: "go",
			source: `package demo
// FakeGoComment
/* FakeGoBlock */
func Run() {
    a := "FakeGoString"
    b := ` + "`FakeGoRawString`" + `
    _ = RealServiceName(a, b)
}
`,
			wantHave:  []string{"RealServiceName"},
			wantNoRef: []string{"FakeGoComment", "FakeGoBlock", "FakeGoString", "FakeGoRawString"},
		},
		{
			name: "rust comments and string literals",
			lang: "rust",
			source: `// FakeRustComment
/* FakeRustBlock */
pub fn run() {
    let s = "FakeRustString";
    let _ = RealEngineState::default();
}
`,
			wantHave:  []string{"RealEngineState"},
			wantNoRef: []string{"FakeRustComment", "FakeRustBlock", "FakeRustString"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res, err := engine.ParseAndExtract(ctx, tc.lang, []byte(tc.source))
			require.NoError(t, err)
			for _, want := range tc.wantHave {
				assert.Contains(t, res.ReferencedConstants, want)
			}
			for _, bad := range tc.wantNoRef {
				assert.NotContains(t, res.ReferencedConstants, bad)
			}
		})
	}
}

func TestASTExportedVisibility(t *testing.T) {
	ctx := context.Background()
	engine, err := NewEngine(ctx)
	require.NoError(t, err)
	defer engine.Close()

	tests := []struct {
		name   string
		lang   string
		source string
		want   map[string]bool
	}{
		{
			name: "typescript comment-prefixed and bottom-clause exports",
			lang: "tsx",
			source: `/* lead comment */ export function CommentExported() {}
function ClauseExported() {}
function TrulyInternal() {}
export { ClauseExported };
`,
			want: map[string]bool{
				"CommentExported": true,
				"ClauseExported":  true,
				"TrulyInternal":   false,
			},
		},
		{
			name: "rust visibility modifier ignores pub in trailing comment",
			lang: "rust",
			source: `pub struct PublicCfg;
struct PrivateCfg; // pub fake
pub(crate) fn crate_api() {}
fn hidden_fn() {} // pub(crate) fake
`,
			want: map[string]bool{
				"PublicCfg":  true,
				"PrivateCfg": false,
				"crate_api":  true,
				"hidden_fn":  false,
			},
		},
		{
			name: "java public vs private/protected vs interface",
			lang: "java",
			source: `public interface Store {
    void save();
}
public class Service {
    public void run() {}
    private void secret() {}
    protected void internalHook() {}
}
`,
			want: map[string]bool{
				"Store":        true,
				"save":         true,
				"Service":      true,
				"run":          true,
				"secret":       false,
				"internalHook": false,
			},
		},
		{
			name: "python decorated top-level vs method vs underscore",
			lang: "python",
			source: `@route("/x")
def top_handler():
    pass

def _private_helper():
    pass

class Box:
    def method(self):
        pass
`,
			want: map[string]bool{
				"top_handler":     true,
				"_private_helper": false,
				"Box":             true,
				"method":          false,
			},
		},
		{
			name: "javascript local exports resolve Exported without cross-polluting tsx cache",
			lang: "javascript",
			source: `export const ApiFlag = 1;
function HelperFn() {}
export { HelperFn };
function internalOnly() {}
`,
			want: map[string]bool{
				"ApiFlag":      true,
				"HelperFn":     true,
				"internalOnly": false,
			},
		},
		{
			name: "cpp static and class access specifiers",
			lang: "cpp",
			source: `static void file_local() {}
void global_api() {}
class Engine {
    void priv_step();
public:
    void pub_step();
};
`,
			want: map[string]bool{
				"file_local": false,
				"global_api": true,
				"priv_step":  false,
				"pub_step":   true,
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res, err := engine.ParseAndExtract(ctx, tc.lang, []byte(tc.source))
			require.NoError(t, err)
			symMap := make(map[string]SymbolMatch)
			for _, s := range res.Symbols {
				symMap[s.Name] = s
			}
			for name, expected := range tc.want {
				sym, ok := symMap[name]
				require.True(t, ok, "expected symbol %s in %+v", name, res.Symbols)
				assert.Equal(t, expected, boolVal(t, sym.Exported), "Exported mismatch for %s", name)
			}
		})
	}
}
