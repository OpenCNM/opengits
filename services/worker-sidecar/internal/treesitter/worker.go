package treesitter

import (
	"bytes"
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
)

// wasmFn narrows api.Function to the single operation the worker exercises so WASM exports can be
// stubbed in tests; wazero marks api.Function with an unexported method that forbids external fakes.
type wasmFn interface {
	Call(ctx context.Context, params ...uint64) ([]uint64, error)
}

// Owned by one borrowing goroutine at a time because Wazero WASM instances are single-threaded.
type worker struct {
	ctx                 context.Context
	rt                  wazero.Runtime
	envMod              api.Module
	malloc              wasmFn
	free                wasmFn
	parserNew           wasmFn
	parserDel           wasmFn
	parserSetLang       wasmFn
	parserParse         wasmFn
	treeRootNode        wasmFn
	nodeStartByte       wasmFn
	nodeEndByte         wasmFn
	queryNew            wasmFn
	cursorNew           wasmFn
	cursorExec          wasmFn
	cursorNext          wasmFn
	capNameForID        wasmFn
	nodeString          wasmFn
	nodeType            wasmFn
	nodeChildCount      wasmFn
	nodeChild           wasmFn
	nodeNamedChildCount wasmFn
	nodeNamedChild      wasmFn
	nodeIsError         wasmFn

	languages map[string]uint64
	queries   map[string]uint64

	// Cache immutable compiled query capture names, parsed predicates, and node type strings per worker.
	capNames        map[uint64]map[uint32]string
	queryPredicates map[uint64]map[uint16][]queryPredicate
	nodeTypeNames   map[string]map[uint32]string
	parserPtr       uint64
	cursorPtr       uint64
	nodeMem         uint64
	matchMem        uint64
	walkCurMem      uint64
	walkChildMem    uint64
	nextTableBase   int32
	nextMemoryBase  int32
	initialMemBytes uint32
	parseCount      int
}

const (
	// Bound per-worker parse count because ts_core.wasm does not export ts_tree_delete,
	// so AST subtrees accumulate in linear memory until worker retirement.
	DefaultMaxWorkerParses = 500

	// Retire once linear memory grows by this delta above initialMemBytes (PatchTsCore starts at 96 MiB).
	DefaultMaxWorkerMemoryBytes = 64 * 1024 * 1024
)

// Fail fast on linear memory write bounds errors so parse never reads stale buffer contents.
func (w *worker) writeMem(ptr uint32, data []byte) error {
	if !w.envMod.Memory().Write(ptr, data) {
		return fmt.Errorf("wasm linear memory write failed at 0x%x (len=%d) — payload may exceed wasm memory bounds", ptr, len(data))
	}
	return nil
}

// Write source and NUL terminator separately to avoid copying or mutating the caller's slice backing array.
func (w *worker) writeSourceNul(ptr uint32, source []byte) error {
	if err := w.writeMem(ptr, source); err != nil {
		return err
	}
	return w.writeMem(ptr+uint32(len(source)), nulByte)
}

var nulByte = []byte{0}

// dlmalloc in ts_core signals allocation failure by returning a null pointer, so every malloc result
// must be null-checked: writing through address 0 would land on static data and parsing would proceed
// on garbage instead of failing.
func wasmMalloc(ctx context.Context, malloc wasmFn, size uint64) (uint64, error) {
	res, err := malloc.Call(ctx, size)
	if err != nil {
		return 0, err
	}
	if len(res) == 0 || res[0] == 0 {
		return 0, fmt.Errorf("wasm malloc returned null (out of linear memory) for %d bytes", size)
	}
	return res[0], nil
}

func (w *worker) captureName(ctx context.Context, queryPtr uint64, capIndex uint32, lenBuf uint64) string {
	if byQuery, ok := w.capNames[queryPtr]; ok {
		if name, ok := byQuery[capIndex]; ok {
			return name
		}
	}
	namePtrRes, err := w.capNameForID.Call(ctx, queryPtr, uint64(capIndex), lenBuf)
	if err != nil {
		return ""
	}
	lenBytes, _ := w.envMod.Memory().Read(uint32(lenBuf), 4)
	nameLen := uint32(lenBytes[0]) | (uint32(lenBytes[1]) << 8) | (uint32(lenBytes[2]) << 16) | (uint32(lenBytes[3]) << 24)
	capNameBytes, _ := w.envMod.Memory().Read(uint32(namePtrRes[0]), nameLen)
	name := string(capNameBytes)
	byQuery, ok := w.capNames[queryPtr]
	if !ok {
		byQuery = make(map[uint32]string, 8)
		w.capNames[queryPtr] = byQuery
	}
	byQuery[capIndex] = name
	return name
}

func (w *worker) shouldRetire() bool {
	if w == nil {
		return false
	}
	if w.parseCount >= DefaultMaxWorkerParses || w.nextTableBase >= 7500 {
		return true
	}
	if w.envMod != nil && w.envMod.Memory() != nil {
		curSize := w.envMod.Memory().Size()
		if w.initialMemBytes > 0 {
			if curSize >= w.initialMemBytes+uint32(DefaultMaxWorkerMemoryBytes) {
				return true
			}
			// Retire before relocated grammar data segments encroach on the allocator headroom.
			const allocatorHeadroomBytes = 16 * 1024 * 1024
			if w.initialMemBytes > allocatorHeadroomBytes && uint32(w.nextMemoryBase) >= w.initialMemBytes-allocatorHeadroomBytes {
				return true
			}
		} else if curSize >= uint32(DefaultMaxWorkerMemoryBytes) {
			return true
		}
	}
	return false
}

func newWorker(ctx context.Context, patchedCore []byte, compileCache wazero.CompilationCache) (*worker, error) {

	// Share CompilationCache across workers so retired instances re-instantiate without recompiling grammars.
	rt := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfig().WithCompilationCache(compileCache))

	wasi_snapshot_preview1.MustInstantiate(ctx, rt)

	compiledCore, err := rt.CompileModule(ctx, patchedCore)
	if err != nil {
		_ = rt.Close(ctx)
		return nil, fmt.Errorf("failed to compile core wasm: %w", err)
	}

	envMod, err := rt.InstantiateModule(ctx, compiledCore, wazero.NewModuleConfig().WithName("env"))
	if err != nil {
		_ = rt.Close(ctx)
		return nil, fmt.Errorf("failed to instantiate env module: %w", err)
	}

	malloc := envMod.ExportedFunction("malloc")
	free := envMod.ExportedFunction("free")

	mallocFn := func(c context.Context, size uint64) (uint64, error) {
		res, err := malloc.Call(c, size)
		if err != nil || len(res) == 0 {
			return 0, err
		}
		return res[0], nil
	}
	freeFn := func(c context.Context, ptr uint64) error {
		_, err := free.Call(c, ptr)
		return err
	}
	if err := registerLibc(ctx, rt, &libcAllocator{malloc: mallocFn, free: freeFn, mem: envMod.Memory()}); err != nil {
		_ = rt.Close(ctx)
		return nil, fmt.Errorf("failed to register libc host module: %w", err)
	}

	parserNew := envMod.ExportedFunction("ts_parser_new")
	parserDel := envMod.ExportedFunction("ts_parser_delete")
	parserSetLang := envMod.ExportedFunction("ts_parser_set_language")
	parserParse := envMod.ExportedFunction("ts_parser_parse_string")
	treeRootNode := envMod.ExportedFunction("ts_tree_root_node")
	nodeStartByte := envMod.ExportedFunction("ts_node_start_byte")
	nodeEndByte := envMod.ExportedFunction("ts_node_end_byte")
	queryNew := envMod.ExportedFunction("ts_query_new")
	cursorNew := envMod.ExportedFunction("ts_query_cursor_new")
	cursorExec := envMod.ExportedFunction("ts_query_cursor_exec")
	cursorNext := envMod.ExportedFunction("ts_query_cursor_next_match")
	capNameForID := envMod.ExportedFunction("ts_query_capture_name_for_id")
	nodeString := envMod.ExportedFunction("ts_node_string")
	nodeType := envMod.ExportedFunction("ts_node_type")
	nodeChildCount := envMod.ExportedFunction("ts_node_child_count")
	nodeChild := envMod.ExportedFunction("ts_node_child")
	nodeNamedChildCount := envMod.ExportedFunction("ts_node_named_child_count")
	nodeNamedChild := envMod.ExportedFunction("ts_node_named_child")
	nodeIsError := envMod.ExportedFunction("ts_node_is_error")

	if malloc == nil || free == nil || parserNew == nil || parserSetLang == nil || parserParse == nil ||
		treeRootNode == nil || nodeStartByte == nil || nodeEndByte == nil || queryNew == nil ||
		cursorNew == nil || cursorExec == nil || cursorNext == nil || capNameForID == nil {
		_ = rt.Close(ctx)
		return nil, fmt.Errorf("missing required Tree-sitter exports in ts_core.wasm")
	}

	pRes, err := parserNew.Call(ctx)
	if err != nil {
		_ = rt.Close(ctx)
		return nil, fmt.Errorf("failed to create parser: %w", err)
	}
	parserPtr := pRes[0]

	cRes, err := cursorNew.Call(ctx)
	if err != nil {
		_ = rt.Close(ctx)
		return nil, fmt.Errorf("failed to create query cursor: %w", err)
	}
	cursorPtr := cRes[0]

	nodeMem, err := wasmMalloc(ctx, malloc, 32)
	if err != nil {
		_ = rt.Close(ctx)
		return nil, fmt.Errorf("failed to allocate node memory: %w", err)
	}

	matchMem, err := wasmMalloc(ctx, malloc, 64)
	if err != nil {
		_ = rt.Close(ctx)
		return nil, fmt.Errorf("failed to allocate match memory: %w", err)
	}

	walkCurMem, err := wasmMalloc(ctx, malloc, 32)
	if err != nil {
		_ = rt.Close(ctx)
		return nil, fmt.Errorf("failed to allocate walk cursor memory: %w", err)
	}

	walkChildMem, err := wasmMalloc(ctx, malloc, 32)
	if err != nil {
		_ = rt.Close(ctx)
		return nil, fmt.Errorf("failed to allocate walk child memory: %w", err)
	}

	return &worker{
		ctx:                 ctx,
		rt:                  rt,
		envMod:              envMod,
		malloc:              malloc,
		free:                free,
		parserNew:           parserNew,
		parserDel:           parserDel,
		parserSetLang:       parserSetLang,
		parserParse:         parserParse,
		treeRootNode:        treeRootNode,
		nodeStartByte:       nodeStartByte,
		nodeEndByte:         nodeEndByte,
		queryNew:            queryNew,
		cursorNew:           cursorNew,
		cursorExec:          cursorExec,
		cursorNext:          cursorNext,
		capNameForID:        capNameForID,
		nodeString:          nodeString,
		nodeType:            nodeType,
		nodeChildCount:      nodeChildCount,
		nodeChild:           nodeChild,
		nodeNamedChildCount: nodeNamedChildCount,
		nodeNamedChild:      nodeNamedChild,
		nodeIsError:         nodeIsError,
		languages:           make(map[string]uint64),
		queries:             make(map[string]uint64),
		capNames:            make(map[uint64]map[uint32]string),
		queryPredicates:     make(map[uint64]map[uint16][]queryPredicate),
		nodeTypeNames:       make(map[string]map[uint32]string),
		parserPtr:           parserPtr,
		cursorPtr:           cursorPtr,
		nodeMem:             nodeMem,
		matchMem:            matchMem,
		walkCurMem:          walkCurMem,
		walkChildMem:        walkChildMem,
		nextTableBase:       100,
		nextMemoryBase:      8388608, // Reserve 0..8MB for ts_core execution stack and static data before placing grammar side-modules.
		initialMemBytes:     envMod.Memory().Size(),
	}, nil
}

func (w *worker) close() error {
	if w.parserDel != nil && w.parserPtr != 0 {
		_, _ = w.parserDel.Call(w.ctx, w.parserPtr)
		w.parserPtr = 0
	}
	if w.nodeMem != 0 {
		_, _ = w.free.Call(w.ctx, w.nodeMem)
		w.nodeMem = 0
	}
	if w.matchMem != 0 {
		_, _ = w.free.Call(w.ctx, w.matchMem)
		w.matchMem = 0
	}
	if w.walkCurMem != 0 {
		_, _ = w.free.Call(w.ctx, w.walkCurMem)
		w.walkCurMem = 0
	}
	if w.walkChildMem != 0 {
		_, _ = w.free.Call(w.ctx, w.walkChildMem)
		w.walkChildMem = 0
	}
	if w.cursorPtr != 0 {
		_, _ = w.free.Call(w.ctx, w.cursorPtr)
		w.cursorPtr = 0
	}
	if w.rt != nil {
		return w.rt.Close(w.ctx)
	}
	return nil
}

func (w *worker) ensureLanguage(lang string) (uint64, error) {
	if lang == "typescript" {
		lang = "tsx"
	}
	if langPtr, ok := w.languages[lang]; ok {
		return langPtr, nil
	}

	rawGrammar, err := loadGrammarWasm(lang)
	if err != nil {
		return 0, err
	}

	tableBase := w.nextTableBase
	dataSize := ParseDataSectionSize(rawGrammar)
	if dataSize == 0 {
		dataSize = 1048576
	}
	alignedSize := int32((dataSize+65535)&^65535) + 65536
	memoryBase := w.nextMemoryBase
	w.nextMemoryBase += alignedSize

	patchedGrammar, gotWasm, err := prepareGrammar(rawGrammar, tableBase, memoryBase, lang)
	if err != nil {
		return 0, fmt.Errorf("failed to prepare grammar for %q: %w", lang, err)
	}

	if len(gotWasm) > 0 {
		cm, err := w.rt.CompileModule(w.ctx, gotWasm)
		if err != nil {
			return 0, fmt.Errorf("failed to compile got.%s: %w", lang, err)
		}
		gotModName := "got." + lang
		_, err = w.rt.InstantiateModule(w.ctx, cm, wazero.NewModuleConfig().WithName(gotModName))
		if err != nil {
			return 0, fmt.Errorf("failed to instantiate %s: %w", gotModName, err)
		}
	}

	cmGrammar, err := w.rt.CompileModule(w.ctx, patchedGrammar)
	if err != nil {
		return 0, fmt.Errorf("failed to compile grammar wasm for %q: %w", lang, err)
	}

	modGrammar, err := w.rt.InstantiateModule(w.ctx, cmGrammar, wazero.NewModuleConfig().WithName(lang))
	if err != nil {
		return 0, fmt.Errorf("failed to instantiate grammar %q: %w", lang, err)
	}

	if ctor := modGrammar.ExportedFunction("__wasm_call_ctors"); ctor != nil {
		if _, err := ctor.Call(w.ctx); err != nil {
			return 0, fmt.Errorf("failed calling __wasm_call_ctors for %q: %w", lang, err)
		}
	}
	if reloc := modGrammar.ExportedFunction("__wasm_apply_data_relocs"); reloc != nil {
		if _, err := reloc.Call(w.ctx); err != nil {
			return 0, fmt.Errorf("failed calling __wasm_apply_data_relocs for %q: %w", lang, err)
		}
	}

	cFnName, ok := LanguageToCFunction[lang]
	if !ok {
		cFnName = "tree_sitter_" + lang
	}
	fn := modGrammar.ExportedFunction(cFnName)
	if fn == nil {
		fn = modGrammar.ExportedFunction("tree_sitter_" + lang)
	}
	if fn == nil {
		return 0, fmt.Errorf("function %q not exported by grammar %q", cFnName, lang)
	}

	res, err := fn.Call(w.ctx)
	if err != nil {
		return 0, fmt.Errorf("calling %s failed: %w", cFnName, err)
	}
	langPtr := res[0]
	w.downgradeGrammarABI(langPtr)

	w.languages[lang] = langPtr
	w.nextTableBase += 50

	return langPtr, nil
}

func (w *worker) downgradeGrammarABI(langPtr uint64) {
	mem := w.envMod.Memory()
	ver, ok := mem.ReadUint32Le(uint32(langPtr))
	if !ok || ver <= 14 {
		return
	}
	stateCount, ok := mem.ReadUint32Le(uint32(langPtr) + 20)
	if !ok || stateCount == 0 {
		mem.WriteUint32Le(uint32(langPtr), 14)
		return
	}
	oldLexModesPtr, ok := mem.ReadUint32Le(uint32(langPtr) + 88)
	if !ok || oldLexModesPtr == 0 {
		mem.WriteUint32Le(uint32(langPtr), 14)
		return
	}
	newLexMem, err := w.malloc.Call(w.ctx, uint64(stateCount*4))
	if err == nil && len(newLexMem) > 0 && newLexMem[0] != 0 {
		newPtr := uint32(newLexMem[0])
		for i := uint32(0); i < stateCount; i++ {
			ls, _ := mem.ReadUint16Le(oldLexModesPtr + i*6)
			els, _ := mem.ReadUint16Le(oldLexModesPtr + i*6 + 2)
			mem.WriteUint16Le(newPtr+i*4, ls)
			mem.WriteUint16Le(newPtr+i*4+2, els)
		}
		mem.WriteUint32Le(uint32(langPtr)+88, newPtr)
	}
	mem.WriteUint32Le(uint32(langPtr), 14)
}

func (w *worker) ensureQuery(lang string, langPtr uint64) (uint64, error) {
	if lang == "typescript" {
		lang = "tsx"
	}
	if qPtr, ok := w.queries[lang]; ok {
		return qPtr, nil
	}

	queryBytes, err := loadQuery(lang)
	if err != nil {
		return 0, err
	}

	qPtr, err := wasmMalloc(w.ctx, w.malloc, uint64(len(queryBytes)+1))
	if err != nil {
		return 0, err
	}
	defer w.free.Call(w.ctx, qPtr)

	if werr := w.writeMem(uint32(qPtr), append(queryBytes, 0)); werr != nil {
		return 0, werr
	}

	errOffPtr, err := wasmMalloc(w.ctx, w.malloc, 4)
	if err != nil {
		return 0, err
	}
	defer w.free.Call(w.ctx, errOffPtr)
	errTypePtr, err := wasmMalloc(w.ctx, w.malloc, 4)
	if err != nil {
		return 0, err
	}
	defer w.free.Call(w.ctx, errTypePtr)

	res, err := w.queryNew.Call(w.ctx, langPtr, qPtr, uint64(len(queryBytes)), errOffPtr, errTypePtr)
	if err != nil {
		return 0, fmt.Errorf("failed to compile query for %q: %w", lang, err)
	}
	queryPtr := res[0]
	if queryPtr == 0 {
		offBytes, _ := w.envMod.Memory().Read(uint32(errOffPtr), 4)
		errOffset := uint32(offBytes[0]) | (uint32(offBytes[1]) << 8) | (uint32(offBytes[2]) << 16) | (uint32(offBytes[3]) << 24)
		return 0, fmt.Errorf("invalid query for %q at byte offset %d", lang, errOffset)
	}

	preds, predErr := parseQueryPredicates(queryBytes)
	if predErr != nil {
		return 0, fmt.Errorf("invalid predicate in query for %q: %w", lang, predErr)
	}
	if len(preds) > 0 {
		w.queryPredicates[queryPtr] = preds
	}

	w.queries[lang] = queryPtr
	return queryPtr, nil
}

func (w *worker) debugAST(ctx context.Context, lang string, source []byte) (string, error) {
	w.parseCount++
	langPtr, err := w.ensureLanguage(lang)
	if err != nil {
		return "", err
	}
	setRes, err := w.parserSetLang.Call(ctx, w.parserPtr, langPtr)
	if err != nil || setRes[0] == 0 {
		return "", fmt.Errorf("failed to set language on parser: %w", err)
	}
	codePtr, err := wasmMalloc(ctx, w.malloc, uint64(len(source)+1))
	if err != nil {
		return "", err
	}
	defer w.free.Call(ctx, codePtr)
	if werr := w.writeSourceNul(uint32(codePtr), source); werr != nil {
		return "", werr
	}

	pRes, err := w.parserParse.Call(ctx, w.parserPtr, 0, codePtr, uint64(len(source)))
	if err != nil || pRes[0] == 0 {
		return "", fmt.Errorf("parse failed: %w", err)
	}
	treePtr := pRes[0]
	defer w.free.Call(ctx, treePtr)

	if _, err := w.treeRootNode.Call(ctx, w.nodeMem, treePtr); err != nil {
		return "", err
	}
	if w.nodeString == nil {
		return "", fmt.Errorf("ts_node_string not available")
	}
	strRes, err := w.nodeString.Call(ctx, w.nodeMem)
	if err != nil {
		return "", err
	}
	strPtr := uint32(strRes[0])
	if strPtr == 0 {
		return "", nil
	}
	defer w.free.Call(ctx, uint64(strPtr))

	var buf []byte
	const chunk = 4096
	for {
		seg, ok := w.envMod.Memory().Read(strPtr, chunk)
		if !ok || len(seg) == 0 {
			if !ok {

				memSize := w.envMod.Memory().Size()
				if rem := int(memSize - strPtr); rem > 0 {
					seg, ok = w.envMod.Memory().Read(strPtr, uint32(rem))
				}
				if !ok || len(seg) == 0 {
					break
				}
			} else {
				break
			}
		}
		if nul := bytes.IndexByte(seg, 0); nul >= 0 {
			buf = append(buf, seg[:nul]...)
			break
		}
		buf = append(buf, seg...)
		strPtr += uint32(len(seg))
		if uint32(len(seg)) < chunk {
			break
		}
	}
	return string(buf), nil
}

func (w *worker) parseAndExtract(ctx context.Context, lang string, source []byte) (*ExtractionResult, error) {
	canonicalLang := lang
	if canonicalLang == "typescript" {
		canonicalLang = "tsx"
	}
	w.parseCount++
	langPtr, err := w.ensureLanguage(canonicalLang)
	if err != nil {
		return nil, err
	}

	queryPtr, err := w.ensureQuery(canonicalLang, langPtr)
	if err != nil {
		return nil, err
	}

	setRes, err := w.parserSetLang.Call(ctx, w.parserPtr, langPtr)
	if err != nil || setRes[0] == 0 {
		return nil, fmt.Errorf("failed to set language on parser: %w", err)
	}

	codePtr, err := wasmMalloc(ctx, w.malloc, uint64(len(source)+1))
	if err != nil {
		return nil, err
	}
	defer w.free.Call(ctx, codePtr)

	if werr := w.writeSourceNul(uint32(codePtr), source); werr != nil {
		return nil, werr
	}

	pRes, err := w.parserParse.Call(ctx, w.parserPtr, 0, codePtr, uint64(len(source)))
	if err != nil {
		return nil, fmt.Errorf("failed to parse string: %w", err)
	}
	treePtr := pRes[0]
	if treePtr == 0 {
		return nil, fmt.Errorf("parser returned null tree")
	}
	defer w.free.Call(ctx, treePtr)

	if _, err := w.treeRootNode.Call(ctx, w.nodeMem, treePtr); err != nil {
		return nil, fmt.Errorf("failed to get root node: %w", err)
	}

	if _, err := w.cursorExec.Call(ctx, w.cursorPtr, queryPtr, w.nodeMem); err != nil {
		return nil, fmt.Errorf("failed to execute query cursor: %w", err)
	}

	lineIdx := newLineIndex(source)
	var packageName string
	var symbols []SymbolMatch
	var callSites []CallMatch
	symbolIdxByNameLine := make(map[string]int)
	seenCalls := make(map[string]bool)

	type rawImport struct {
		module string
		start  uint32
		end    uint32
	}
	type rawBinding struct {
		name   string
		alias  string
		offset uint32
	}
	type scopedImportItem struct {
		prefix string
		item   string
		alias  string
	}
	type scriptBlockSpan struct {
		blockStart uint32
		blockEnd   uint32
		bodyStart  uint32
		bodyEnd    uint32
		lang       string
		isExpr     bool
	}
	type rustUseScope struct {
		prefix string
		start  uint32
		end    uint32
	}
	type rustUseLeaf struct {
		path       string
		binding    string
		alias      string
		isSelf     bool
		isWildcard bool
		start      uint32
		end        uint32
	}
	var rawImports []rawImport
	var rawBindings []rawBinding
	var rawBlankOffsets []uint32
	var rawDotOffsets []uint32
	var scopedImports []scopedImportItem
	var scriptBlocks []scriptBlockSpan
	scriptBlockBySpan := make(map[byteSpan]int)
	var rustUseScopes []rustUseScope
	var rustUseLeaves []rustUseLeaf
	type rustAttrSpan struct {
		start uint32
		end   uint32
		text  string
	}
	var rustAttrs []rustAttrSpan
	var rustModSpans []byteSpan
	var symbolSpans []byteSpan
	var modDecls []string
	seenModDecls := make(map[string]bool)
	rustWildcardIdx := make(map[string]int)
	predsByPattern := w.queryPredicates[queryPtr]
	var matchCaps []matchCapture

	lenBufPtr, err := wasmMalloc(ctx, w.malloc, 4)
	if err != nil {
		return nil, err
	}
	defer w.free.Call(ctx, lenBufPtr)

	for {
		mRes, err := w.cursorNext.Call(ctx, w.cursorPtr, w.matchMem)
		if err != nil {

			// Propagate cursor execution errors instead of treating WASM traps or OOM as end-of-matches.
			return nil, fmt.Errorf("query cursor next failed: %w", err)
		}
		if mRes[0] == 0 {
			break
		}

		matchBytes, ok := w.envMod.Memory().Read(uint32(w.matchMem), 12)
		if !ok {
			break
		}
		patternIndex := uint16(matchBytes[4]) | (uint16(matchBytes[5]) << 8)
		captureCount := uint16(matchBytes[6]) | (uint16(matchBytes[7]) << 8)
		capturesPtr := uint32(matchBytes[8]) | (uint32(matchBytes[9]) << 8) | (uint32(matchBytes[10]) << 16) | (uint32(matchBytes[11]) << 24)

		matchCaps = matchCaps[:0]
		for i := uint16(0); i < captureCount; i++ {
			capOffset := capturesPtr + uint32(i)*28
			capNodePtr := capOffset
			capIndexBytes, ok := w.envMod.Memory().Read(capOffset+24, 4)
			if !ok {
				continue
			}
			capIndex := uint32(capIndexBytes[0]) | (uint32(capIndexBytes[1]) << 8) | (uint32(capIndexBytes[2]) << 16) | (uint32(capIndexBytes[3]) << 24)

			capName := w.captureName(ctx, queryPtr, capIndex, lenBufPtr)
			if capName == "" {
				continue
			}

			sbRes, err := w.nodeStartByte.Call(ctx, uint64(capNodePtr))
			if err != nil {
				continue
			}
			ebRes, err := w.nodeEndByte.Call(ctx, uint64(capNodePtr))
			if err != nil {
				continue
			}
			matchCaps = append(matchCaps, matchCapture{
				name:  capName,
				start: uint32(sbRes[0]),
				end:   uint32(ebRes[0]),
			})
		}

		if len(predsByPattern) > 0 {
			if preds := predsByPattern[patternIndex]; len(preds) > 0 && !evalPatternPredicates(preds, matchCaps, source) {
				continue
			}
		}

		var defKind string
		var isMethod bool
		var isTraitImpl bool
		var hasExplicitExport bool
		var explicitExport bool
		var defStart, defEnd uint32
		var symName string
		var isCall bool
		var isSelector bool
		var callQualifier string
		var callName string
		var callLine int
		var isImportStmt bool
		var stmtStart, stmtEnd uint32
		var importSource string
		var importStart, importEnd uint32
		var importBinding string
		var importAlias string
		var bindingOffset uint32
		var hasBlankImport bool
		var blankOffset uint32
		var hasDotImport bool
		var dotOffset uint32
		var scopedPrefix, scopedItem, scopedAlias string
		var hasScriptBlock bool
		var scriptBlockSpanVal byteSpan
		var scriptBodyStart, scriptBodyEnd uint32
		var hasScriptBody bool
		var scriptLang string
		var scriptExprStart, scriptExprEnd uint32
		var hasScriptExpr bool
		var ruPrefix string
		var ruListStart, ruListEnd uint32
		var hasRUList bool
		var ruLeafPath string
		var ruLeafBinding string
		var ruLeafAlias string
		var ruIsSelf bool
		var ruIsWildcard bool
		var ruLeafStart, ruLeafEnd uint32
		var hasRULeaf bool

		for _, mc := range matchCaps {
			capName := mc.name
			sb := mc.start
			eb := mc.end

			if strings.HasPrefix(capName, "_") {
				continue
			}
			if capName == "package.name" {
				if packageName == "" && int(eb) <= len(source) && sb <= eb {
					packageName = strings.TrimSpace(string(source[sb:eb]))
				}
			} else if capName == "definition.private" {
				hasExplicitExport = true
				explicitExport = false
			} else if capName == "definition.export" {
				hasExplicitExport = true
				explicitExport = true
			} else if strings.HasPrefix(capName, "definition.") {
				sub := strings.TrimPrefix(capName, "definition.")
				if sub == "function" || sub == "method" || sub == "trait_method" {
					defKind = "function"
					if sub == "method" || sub == "trait_method" {
						isMethod = true
					}
					if sub == "trait_method" {
						isTraitImpl = true
					}
				} else {
					defKind = "type"
				}
				defStart = sb
				defEnd = eb
			} else if capName == "reference.call" {
				isCall = true
			} else if capName == "call.operand" {
				isSelector = true
				if int(eb) <= len(source) && sb <= eb {
					op := strings.TrimSpace(string(source[sb:eb]))
					if isSimpleASTQualifier(op) {
						callQualifier = op
					}
				}
			} else if capName == "mod.name" {
				if int(eb) <= len(source) && sb <= eb {
					modName := strings.TrimSpace(string(source[sb:eb]))
					if modName != "" && !seenModDecls[modName] {
						seenModDecls[modName] = true
						modDecls = append(modDecls, modName)
					}
				}
			} else if capName == "rust.attr" {
				if int(eb) <= len(source) && sb <= eb {
					rustAttrs = append(rustAttrs, rustAttrSpan{
						start: sb,
						end:   eb,
						text:  string(source[sb:eb]),
					})
				}
			} else if capName == "rust.mod" {
				if eb > sb && int(eb) <= len(source) {
					rustModSpans = append(rustModSpans, byteSpan{start: sb, end: eb})
				}
			} else if capName == "import" || capName == "import.statement" {
				isImportStmt = true
				stmtStart = sb
				stmtEnd = eb
			} else if capName == "import.source" {
				if int(eb) <= len(source) && sb <= eb {
					mod := normalizeImportSource(string(source[sb:eb]))
					if mod != "" {
						importSource = mod
						importStart = sb
						importEnd = eb
					}
				}
			} else if capName == "import.binding" {
				if int(eb) <= len(source) && sb <= eb {
					bName := strings.TrimSpace(string(source[sb:eb]))
					if bName != "" {
						importBinding = bName
						bindingOffset = sb
					}
				}
			} else if capName == "import.alias" {
				if int(eb) <= len(source) && sb <= eb {
					aName := strings.TrimSpace(string(source[sb:eb]))
					if aName != "" {
						importAlias = aName
						if bindingOffset == 0 {
							bindingOffset = sb
						}
					}
				}
			} else if capName == "import.blank" {
				hasBlankImport = true
				blankOffset = sb
			} else if capName == "import.dot" {
				hasDotImport = true
				dotOffset = sb
			} else if capName == "scoped_import.prefix" {
				if int(eb) <= len(source) && sb <= eb {
					scopedPrefix = strings.TrimSpace(string(source[sb:eb]))
				}
			} else if capName == "scoped_import.item" {
				if int(eb) <= len(source) && sb <= eb {
					scopedItem = strings.TrimSpace(string(source[sb:eb]))
				}
			} else if capName == "scoped_import.alias" {
				if int(eb) <= len(source) && sb <= eb {
					scopedAlias = strings.TrimSpace(string(source[sb:eb]))
				}
			} else if capName == "script.block" {
				hasScriptBlock = true
				scriptBlockSpanVal = byteSpan{start: sb, end: eb}
			} else if capName == "script.body" {
				if eb > sb && int(eb) <= len(source) {
					hasScriptBody = true
					scriptBodyStart = sb
					scriptBodyEnd = eb
				}
			} else if capName == "script.lang" {
				if int(eb) <= len(source) && sb <= eb {
					scriptLang = strings.TrimSpace(strings.Trim(string(source[sb:eb]), `"'`))
				}
			} else if capName == "script.expr" {
				if eb > sb && int(eb) <= len(source) {
					hasScriptExpr = true
					scriptExprStart = sb
					scriptExprEnd = eb
				}
			} else if capName == "rust_use.prefix" {
				if int(eb) <= len(source) && sb <= eb {
					ruPrefix = strings.TrimSpace(string(source[sb:eb]))
				}
			} else if capName == "rust_use.list" {
				ruListStart = sb
				ruListEnd = eb
				hasRUList = true
			} else if capName == "rust_use.leaf" {
				if int(eb) <= len(source) && sb <= eb {
					txt := strings.TrimSpace(string(source[sb:eb]))
					if txt != "" {
						ruLeafPath = txt
						ruLeafBinding = txt
						ruLeafStart = sb
						ruLeafEnd = eb
						hasRULeaf = true
					}
				}
			} else if capName == "rust_use.self" {
				ruIsSelf = true
				ruLeafStart = sb
				ruLeafEnd = eb
				hasRULeaf = true
			} else if capName == "rust_use.scoped_leaf" {
				if int(eb) <= len(source) && sb <= eb {
					txt := strings.TrimSpace(string(source[sb:eb]))
					if txt != "" {
						ruLeafPath = txt
						ruLeafStart = sb
						ruLeafEnd = eb
						hasRULeaf = true
					}
				}
			} else if capName == "rust_use.binding" {
				if int(eb) <= len(source) && sb <= eb {
					ruLeafBinding = strings.TrimSpace(string(source[sb:eb]))
				}
			} else if capName == "rust_use.alias" {
				if int(eb) <= len(source) && sb <= eb {
					ruLeafAlias = strings.TrimSpace(string(source[sb:eb]))
				}
			} else if capName == "rust_use.wildcard_path" {
				if int(eb) <= len(source) && sb <= eb {
					ruLeafPath = strings.TrimSpace(string(source[sb:eb]))
				}
			} else if capName == "rust_use.wildcard" {
				ruIsWildcard = true
				ruLeafStart = sb
				ruLeafEnd = eb
				hasRULeaf = true
			} else if capName == "name" || strings.HasSuffix(capName, ".name") {
				if int(eb) <= len(source) && sb <= eb {
					txt := string(source[sb:eb])
					if isCall {
						callName = txt
						callLine, _ = lineIdx.getPosition(int(sb))
					} else {
						symName = txt
					}
				}
			}
		}

		if isCall && callName != "" {
			key := fmt.Sprintf("%s@%d@%s@%t", callName, callLine, callQualifier, isSelector)
			if !seenCalls[key] {
				seenCalls[key] = true
				callSites = append(callSites, CallMatch{
					Name:       callName,
					Line:       callLine,
					Qualifier:  callQualifier,
					IsSelector: isSelector,
				})
			}
		}

		if importSource != "" {
			sStart := importStart
			sEnd := importEnd
			if isImportStmt && stmtEnd > stmtStart {
				sStart = stmtStart
				sEnd = stmtEnd
			}
			rawImports = append(rawImports, rawImport{
				module: importSource,
				start:  sStart,
				end:    sEnd,
			})
		}

		if importBinding != "" || importAlias != "" {
			rawBindings = append(rawBindings, rawBinding{
				name:   importBinding,
				alias:  importAlias,
				offset: bindingOffset,
			})
		}
		if hasRUList && ruPrefix != "" {
			rustUseScopes = append(rustUseScopes, rustUseScope{
				prefix: ruPrefix,
				start:  ruListStart,
				end:    ruListEnd,
			})
		}
		if hasRULeaf {
			leaf := rustUseLeaf{
				path:       ruLeafPath,
				binding:    ruLeafBinding,
				alias:      ruLeafAlias,
				isSelf:     ruIsSelf,
				isWildcard: ruIsWildcard,
				start:      ruLeafStart,
				end:        ruLeafEnd,
			}
			if ruIsWildcard {
				wKey := fmt.Sprintf("%d:%d", ruLeafStart, ruLeafEnd)
				if idx, exists := rustWildcardIdx[wKey]; exists {
					if leaf.path != "" && rustUseLeaves[idx].path == "" {
						rustUseLeaves[idx] = leaf
					}
				} else {
					rustWildcardIdx[wKey] = len(rustUseLeaves)
					rustUseLeaves = append(rustUseLeaves, leaf)
				}
			} else {
				rustUseLeaves = append(rustUseLeaves, leaf)
			}
		}
		if hasBlankImport {
			rawBlankOffsets = append(rawBlankOffsets, blankOffset)
		}
		if hasDotImport {
			rawDotOffsets = append(rawDotOffsets, dotOffset)
		}
		if scopedPrefix != "" && scopedItem != "" {
			scopedImports = append(scopedImports, scopedImportItem{
				prefix: scopedPrefix,
				item:   scopedItem,
				alias:  scopedAlias,
			})
		}
		if hasScriptBlock {
			if idx, ok := scriptBlockBySpan[scriptBlockSpanVal]; ok {
				if hasScriptBody {
					scriptBlocks[idx].bodyStart = scriptBodyStart
					scriptBlocks[idx].bodyEnd = scriptBodyEnd
				}
				if scriptLang != "" {
					scriptBlocks[idx].lang = scriptLang
				}
			} else {
				scriptBlockBySpan[scriptBlockSpanVal] = len(scriptBlocks)
				scriptBlocks = append(scriptBlocks, scriptBlockSpan{
					blockStart: scriptBlockSpanVal.start,
					blockEnd:   scriptBlockSpanVal.end,
					bodyStart:  scriptBodyStart,
					bodyEnd:    scriptBodyEnd,
					lang:       scriptLang,
				})
			}
		} else if hasScriptExpr {
			scriptBlocks = append(scriptBlocks, scriptBlockSpan{
				bodyStart: scriptExprStart,
				bodyEnd:   scriptExprEnd,
				isExpr:    true,
			})
		}

		if defKind != "" {
			if symName == "" && defEnd > defStart && int(defEnd) <= len(source) {

				firstLine := strings.Split(string(source[defStart:defEnd]), "\n")[0]
				fields := strings.Fields(firstLine)
				if len(fields) > 1 {
					symName = fields[1]
				}
			}

			if symName != "" {
				startLine, startCol := lineIdx.getPosition(int(defStart))
				endByte := int(defEnd)
				if endByte > int(defStart) && endByte <= len(source) && source[endByte-1] == '\n' {
					endByte--
				}
				endLine, endCol := lineIdx.getPosition(endByte)

				lineKey := fmt.Sprintf("%s@%d", symName, startLine)
				if idx, exists := symbolIdxByNameLine[lineKey]; exists {
					if symbols[idx].Kind != "function" && defKind == "function" {
						symbols[idx].Kind = "function"
					}
					if isMethod {
						symbols[idx].IsMethod = true
					}
					if isTraitImpl {
						symbols[idx].IsTraitImpl = true
					}
					if hasExplicitExport && symbols[idx].Exported == nil {
						v := explicitExport
						symbols[idx].Exported = &v
					}
				} else {
					var expPtr *bool
					if hasExplicitExport {
						v := explicitExport
						expPtr = &v
					}
					symbolIdxByNameLine[lineKey] = len(symbols)
					symbolSpans = append(symbolSpans, byteSpan{start: defStart, end: defEnd})
					symbols = append(symbols, SymbolMatch{
						Name:        symName,
						Kind:        defKind,
						StartLine:   startLine,
						EndLine:     endLine,
						StartCol:    startCol,
						EndCol:      endCol,
						IsMethod:    isMethod,
						IsTraitImpl: isTraitImpl,
						Exported:    expPtr,
					})
				}
			}
		}
	}

	importMap := make(map[string]*ImportMatch)
	var importsOrder []string
	hasBlankSpec := make(map[string]bool)
	hasNonBlankSpec := make(map[string]bool)

	containsOffset := func(offsets []uint32, start, end uint32) bool {
		for _, off := range offsets {
			if off >= start && off <= end {
				return true
			}
		}
		return false
	}

	for _, imp := range rawImports {
		if _, exists := importMap[imp.module]; !exists {
			importMap[imp.module] = &ImportMatch{
				Module:   imp.module,
				Bindings: []string{},
			}
			importsOrder = append(importsOrder, imp.module)
		}
		if containsOffset(rawBlankOffsets, imp.start, imp.end) {
			hasBlankSpec[imp.module] = true
		} else {
			hasNonBlankSpec[imp.module] = true
		}
		if containsOffset(rawDotOffsets, imp.start, imp.end) {
			importMap[imp.module].Dot = true
		}
	}
	for mod, match := range importMap {
		if hasBlankSpec[mod] && !hasNonBlankSpec[mod] {
			match.Blank = true
		}
	}
	for _, b := range rawBindings {
		for _, imp := range rawImports {
			if b.offset >= imp.start && b.offset <= imp.end {
				if match := importMap[imp.module]; match != nil {
					if b.name != "" {
						hasB := false
						for _, existing := range match.Bindings {
							if existing == b.name {
								hasB = true
								break
							}
						}
						if !hasB {
							match.Bindings = append(match.Bindings, b.name)
						}
					}
					if b.alias != "" && b.alias != b.name {
						if match.Aliases == nil {
							match.Aliases = make(map[string]string)
						}
						orig := b.name
						if orig == "" {
							orig = "*"
						}
						match.Aliases[b.alias] = orig
					}
				}
				break
			}
		}
	}

	if len(rustUseLeaves) > 0 {
		sort.SliceStable(rustUseScopes, func(i, j int) bool {
			return rustUseScopes[i].start < rustUseScopes[j].start
		})
		ensureImport := func(mod string) *ImportMatch {
			if match, exists := importMap[mod]; exists {
				return match
			}
			m := &ImportMatch{
				Module:   mod,
				Bindings: []string{},
			}
			importMap[mod] = m
			importsOrder = append(importsOrder, mod)
			return m
		}
		appendBinding := func(match *ImportMatch, b string) {
			if b == "" {
				return
			}
			for _, existing := range match.Bindings {
				if existing == b {
					return
				}
			}
			match.Bindings = append(match.Bindings, b)
		}
		for _, leaf := range rustUseLeaves {
			var parts []string
			for _, sc := range rustUseScopes {
				if sc.start <= leaf.start && leaf.end <= sc.end {
					parts = append(parts, sc.prefix)
				}
			}
			if !leaf.isSelf && leaf.path != "" {
				parts = append(parts, leaf.path)
			}
			fullMod := strings.Join(parts, "::")
			if fullMod == "" {
				continue
			}
			match := ensureImport(fullMod)
			if leaf.isWildcard {
				match.Dot = true
				continue
			}
			binding := leaf.binding
			if leaf.isSelf {
				lastSeg := fullMod
				if idx := strings.LastIndex(fullMod, "::"); idx >= 0 {
					lastSeg = fullMod[idx+2:]
				}
				if lastSeg != "crate" && lastSeg != "super" && lastSeg != "self" {
					binding = lastSeg
				}
			} else if binding == "" && leaf.path != "" {
				binding = leaf.path
				if idx := strings.LastIndex(leaf.path, "::"); idx >= 0 {
					binding = leaf.path[idx+2:]
				}
			}
			appendBinding(match, binding)
			if leaf.alias != "" && leaf.alias != binding {
				if match.Aliases == nil {
					match.Aliases = make(map[string]string)
				}
				orig := binding
				if orig == "" {
					orig = "*"
				}
				match.Aliases[leaf.alias] = orig
			}
		}
	}

	if len(rustAttrs) > 0 && len(symbols) > 0 {
		sort.SliceStable(rustAttrs, func(i, j int) bool {
			return rustAttrs[i].start < rustAttrs[j].start
		})
		hasAttachedAttr := func(itemStart uint32, pred func(string) bool) bool {
			cursor := itemStart
			idx := sort.Search(len(rustAttrs), func(i int) bool {
				return rustAttrs[i].end > itemStart
			}) - 1
			for idx >= 0 {
				a := rustAttrs[idx]
				if a.end > cursor {
					idx--
					continue
				}
				if !isRustWhitespaceOrComment(source[a.end:cursor]) {
					break
				}
				if pred(a.text) {
					return true
				}
				cursor = a.start
				idx--
			}
			return false
		}
		var testModSpans []byteSpan
		for _, ms := range rustModSpans {
			if hasAttachedAttr(ms.start, isRustCfgTestAttr) {
				testModSpans = append(testModSpans, ms)
			}
		}
		for i := range symbols {
			if i >= len(symbolSpans) {
				break
			}
			sp := symbolSpans[i]
			for _, ts := range testModSpans {
				if sp.start >= ts.start && sp.end <= ts.end {
					symbols[i].IsTest = true
					break
				}
			}
			if !symbols[i].IsTest && hasAttachedAttr(sp.start, isRustTestFnAttr) {
				symbols[i].IsTest = true
			}
		}
	}

	if len(scopedImports) > 0 {
		sep := "."
		if canonicalLang == "php" {
			sep = `\`
		}
		for _, si := range scopedImports {
			mod := si.prefix + sep + si.item
			match := importMap[mod]
			if match == nil {
				match = &ImportMatch{
					Module:   mod,
					Bindings: []string{},
				}
				importMap[mod] = match
				importsOrder = append(importsOrder, mod)
			}
			leaf := si.item
			if idx := strings.LastIndex(leaf, sep); idx >= 0 {
				leaf = leaf[idx+len(sep):]
			}
			if leaf != "" {
				hasB := false
				for _, existing := range match.Bindings {
					if existing == leaf {
						hasB = true
						break
					}
				}
				if !hasB {
					match.Bindings = append(match.Bindings, leaf)
				}
			}
			if si.alias != "" && si.alias != leaf {
				if match.Aliases == nil {
					match.Aliases = make(map[string]string)
				}
				orig := leaf
				if orig == "" {
					orig = "*"
				}
				match.Aliases[si.alias] = orig
			}
		}
	}

	if canonicalLang == "elixir" {
		for _, mod := range importsOrder {
			match := importMap[mod]
			if match == nil || len(match.Bindings) > 0 {
				continue
			}
			leaf := mod
			if idx := strings.LastIndex(leaf, "."); idx >= 0 {
				leaf = leaf[idx+1:]
			}
			if leaf != "" {
				match.Bindings = append(match.Bindings, leaf)
			}
		}
	}

	var finalImports []ImportMatch
	for _, mod := range importsOrder {
		if match := importMap[mod]; match != nil {
			finalImports = append(finalImports, *match)
		}
	}

	// Walk the already-parsed tree once (before any sub-parse overwrites w.nodeMem) to extract
	// code-only referenced constants (excluding comments/strings) and AST symbol visibility.
	refSet := make(map[string]bool)
	w.walkASTForRefsAndVisibility(ctx, canonicalLang, source, symbols, symbolSpans, refSet)

	// Sub-parse embedded <script> / template expressions (e.g. Vue/Svelte) after completing outer tree walk.
	for _, sb := range scriptBlocks {
		if sb.bodyEnd <= sb.bodyStart || int(sb.bodyEnd) > len(source) {
			continue
		}
		snippet := source[sb.bodyStart:sb.bodyEnd]
		if sb.isExpr {
			trimmedExpr := strings.TrimSpace(string(snippet))
			if trimmedExpr == "" || strings.HasPrefix(trimmedExpr, "@") {
				continue
			}
		}
		subLang := "javascript"
		lowerSub := strings.ToLower(sb.lang)
		if lowerSub == "ts" || lowerSub == "tsx" || lowerSub == "typescript" {
			subLang = "tsx"
		}
		subRes, subErr := w.parseAndExtract(ctx, subLang, snippet)
		if subErr != nil || subRes == nil {
			continue
		}
		baseLine, baseCol := lineIdx.getPosition(int(sb.bodyStart))
		if !sb.isExpr {
			for _, sym := range subRes.Symbols {
				adjStart := sym.StartLine + baseLine - 1
				adjEnd := sym.EndLine + baseLine - 1
				adjStartCol := sym.StartCol
				if sym.StartLine == 1 {
					adjStartCol += baseCol
				}
				adjEndCol := sym.EndCol
				if sym.EndLine == 1 {
					adjEndCol += baseCol
				}
				lineKey := fmt.Sprintf("%s@%d", sym.Name, adjStart)
				if _, exists := symbolIdxByNameLine[lineKey]; exists {
					continue
				}
				symbolIdxByNameLine[lineKey] = len(symbols)
				symbols = append(symbols, SymbolMatch{
					Name:        sym.Name,
					Kind:        sym.Kind,
					StartLine:   adjStart,
					EndLine:     adjEnd,
					StartCol:    adjStartCol,
					EndCol:      adjEndCol,
					IsMethod:    sym.IsMethod,
					IsTraitImpl: sym.IsTraitImpl,
					IsTest:      sym.IsTest,
					Exported:    sym.Exported,
				})
			}
			for _, imp := range subRes.Imports {
				finalImports = mergeImportMatch(finalImports, imp)
			}
		}
		for _, cs := range subRes.CallSites {
			adjLine := cs.Line + baseLine - 1
			key := fmt.Sprintf("%s@%d@%s@%t", cs.Name, adjLine, cs.Qualifier, cs.IsSelector)
			if seenCalls[key] {
				continue
			}
			seenCalls[key] = true
			callSites = append(callSites, CallMatch{
				Name:       cs.Name,
				Line:       adjLine,
				Qualifier:  cs.Qualifier,
				IsSelector: cs.IsSelector,
			})
		}
		for _, rc := range subRes.ReferencedConstants {
			refSet[rc] = true
		}
	}

	refConstants := make([]string, 0, len(refSet))
	for rc := range refSet {
		refConstants = append(refConstants, rc)
	}
	sort.Strings(refConstants)

	return &ExtractionResult{
		PackageName:         packageName,
		Symbols:             symbols,
		CallSites:           callSites,
		Imports:             finalImports,
		ModDecls:            modDecls,
		ReferencedConstants: refConstants,
	}, nil
}

type byteSpan struct {
	start uint32
	end   uint32
}

type matchCapture struct {
	name  string
	start uint32
	end   uint32
}

type queryPredicateKind int

const (
	predEq queryPredicateKind = iota
	predNotEq
	predMatch
	predNotMatch
	predAnyOf
)

type queryPredicate struct {
	kind       queryPredicateKind
	capture    string
	otherCap   string
	literal    string
	literalSet map[string]bool
	re         *regexp.Regexp
}

// parseQueryPredicates extracts #eq?, #not-eq?, #match?, #not-match?, and #any-of? predicates
// keyed by 0-based top-level pattern index because ts_core.wasm does not export ts_query_predicates_for_pattern.
func parseQueryPredicates(queryBytes []byte) (map[uint16][]queryPredicate, error) {
	preds := make(map[uint16][]queryPredicate)
	n := len(queryBytes)
	patIdx := uint16(0)
	i := 0

	for i < n {
		b := queryBytes[i]
		if b == ';' {
			for i < n && queryBytes[i] != '\n' {
				i++
			}
			continue
		}
		if b == ' ' || b == '\t' || b == '\n' || b == '\r' {
			i++
			continue
		}
		if b != '(' && b != '[' {
			i++
			continue
		}

		patStart := i
		depth := 0
		inStr := false
		for i < n {
			c := queryBytes[i]
			if inStr {
				if c == '\\' && i+1 < n {
					i += 2
					continue
				}
				if c == '"' {
					inStr = false
				}
				i++
				continue
			}
			if c == ';' {
				for i < n && queryBytes[i] != '\n' {
					i++
				}
				continue
			}
			if c == '"' {
				inStr = true
				i++
				continue
			}
			if c == '(' || c == '[' {
				depth++
			} else if c == ')' || c == ']' {
				depth--
				if depth == 0 {
					i++
					break
				}
			}
			i++
		}

		form := queryBytes[patStart:i]
		formPreds, err := extractFormPredicates(form)
		if err != nil {
			return nil, err
		}
		if len(formPreds) > 0 {
			preds[patIdx] = formPreds
		}
		patIdx++
	}

	return preds, nil
}

func extractFormPredicates(form []byte) ([]queryPredicate, error) {
	var out []queryPredicate
	n := len(form)
	i := 0
	inStr := false

	for i < n {
		c := form[i]
		if inStr {
			if c == '\\' && i+1 < n {
				i += 2
				continue
			}
			if c == '"' {
				inStr = false
			}
			i++
			continue
		}
		if c == ';' {
			for i < n && form[i] != '\n' {
				i++
			}
			continue
		}
		if c == '"' {
			inStr = true
			i++
			continue
		}
		if c == '(' {
			j := i + 1
			for j < n && (form[j] == ' ' || form[j] == '\t' || form[j] == '\n' || form[j] == '\r') {
				j++
			}
			if j < n && form[j] == '#' {
				pStart := j
				depth := 1
				k := j
				pInStr := false
				for k < n && depth > 0 {
					ch := form[k]
					if pInStr {
						if ch == '\\' && k+1 < n {
							k += 2
							continue
						}
						if ch == '"' {
							pInStr = false
						}
						k++
						continue
					}
					if ch == '"' {
						pInStr = true
					} else if ch == '(' {
						depth++
					} else if ch == ')' {
						depth--
						if depth == 0 {
							break
						}
					}
					k++
				}
				pred, ok, err := parseSinglePredicate(form[pStart:k])
				if err != nil {
					return nil, err
				}
				if ok {
					out = append(out, pred)
				}
				i = k + 1
				continue
			}
		}
		i++
	}
	return out, nil
}

func parseSinglePredicate(body []byte) (queryPredicate, bool, error) {
	tokens := tokenizePredicateArgs(body)
	if len(tokens) < 3 {
		return queryPredicate{}, false, nil
	}
	op := tokens[0]
	var kind queryPredicateKind
	switch op {
	case "#eq?":
		kind = predEq
	case "#not-eq?":
		kind = predNotEq
	case "#match?":
		kind = predMatch
	case "#not-match?":
		kind = predNotMatch
	case "#any-of?":
		kind = predAnyOf
	default:
		return queryPredicate{}, false, nil
	}

	capTok := tokens[1]
	if !strings.HasPrefix(capTok, "@") {
		return queryPredicate{}, false, fmt.Errorf("predicate %s expected @capture, got %q", op, capTok)
	}
	capName := strings.TrimPrefix(capTok, "@")

	if kind == predAnyOf {
		set := make(map[string]bool, len(tokens)-2)
		for _, tok := range tokens[2:] {
			set[unquoteSexpString(tok)] = true
		}
		return queryPredicate{kind: kind, capture: capName, literalSet: set}, true, nil
	}

	arg2 := tokens[2]
	if (kind == predEq || kind == predNotEq) && strings.HasPrefix(arg2, "@") {
		return queryPredicate{
			kind:     kind,
			capture:  capName,
			otherCap: strings.TrimPrefix(arg2, "@"),
		}, true, nil
	}

	lit := unquoteSexpString(arg2)
	pred := queryPredicate{
		kind:    kind,
		capture: capName,
		literal: lit,
	}
	if kind == predMatch || kind == predNotMatch {
		re, err := regexp.Compile(lit)
		if err != nil {
			return queryPredicate{}, false, fmt.Errorf("invalid regex %q in %s: %w", lit, op, err)
		}
		pred.re = re
	}
	return pred, true, nil
}

func tokenizePredicateArgs(body []byte) []string {
	var tokens []string
	n := len(body)
	i := 0
	for i < n {
		for i < n && (body[i] == ' ' || body[i] == '\t' || body[i] == '\n' || body[i] == '\r') {
			i++
		}
		if i >= n {
			break
		}
		if body[i] == '"' {
			start := i
			i++
			for i < n {
				if body[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				if body[i] == '"' {
					i++
					break
				}
				i++
			}
			tokens = append(tokens, string(body[start:i]))
			continue
		}
		start := i
		for i < n && body[i] != ' ' && body[i] != '\t' && body[i] != '\n' && body[i] != '\r' {
			i++
		}
		tokens = append(tokens, string(body[start:i]))
	}
	return tokens
}

func unquoteSexpString(tok string) string {
	if len(tok) < 2 || tok[0] != '"' || tok[len(tok)-1] != '"' {
		return tok
	}
	inner := tok[1 : len(tok)-1]
	var sb strings.Builder
	sb.Grow(len(inner))
	for i := 0; i < len(inner); i++ {
		if inner[i] == '\\' && i+1 < len(inner) {
			switch inner[i+1] {
			case 'n':
				sb.WriteByte('\n')
			case 't':
				sb.WriteByte('\t')
			case 'r':
				sb.WriteByte('\r')
			default:
				sb.WriteByte(inner[i+1])
			}
			i++
			continue
		}
		sb.WriteByte(inner[i])
	}
	return sb.String()
}

func evalPatternPredicates(preds []queryPredicate, caps []matchCapture, source []byte) bool {
	for _, pred := range preds {
		var matchedVals []string
		for _, c := range caps {
			if c.name == pred.capture && int(c.end) <= len(source) && c.start <= c.end {
				matchedVals = append(matchedVals, string(source[c.start:c.end]))
			}
		}
		if len(matchedVals) == 0 {
			return false
		}
		if pred.otherCap != "" {
			var otherVals []string
			for _, c := range caps {
				if c.name == pred.otherCap && int(c.end) <= len(source) && c.start <= c.end {
					otherVals = append(otherVals, string(source[c.start:c.end]))
				}
			}
			if len(otherVals) == 0 {
				return false
			}
			same := false
			for _, a := range matchedVals {
				for _, b := range otherVals {
					if a == b {
						same = true
						break
					}
				}
			}
			if pred.kind == predEq && !same {
				return false
			}
			if pred.kind == predNotEq && same {
				return false
			}
			continue
		}

		for _, val := range matchedVals {
			switch pred.kind {
			case predEq:
				if val != pred.literal {
					return false
				}
			case predNotEq:
				if val == pred.literal {
					return false
				}
			case predMatch:
				if !pred.re.MatchString(val) {
					return false
				}
			case predNotMatch:
				if pred.re.MatchString(val) {
					return false
				}
			case predAnyOf:
				if !pred.literalSet[val] {
					return false
				}
			}
		}
	}
	return true
}

func normalizeImportSource(raw string) string {
	mod := strings.TrimSpace(raw)
	mod = strings.Trim(mod, `"'`+"`")
	if strings.HasPrefix(mod, "<") && strings.HasSuffix(mod, ">") && len(mod) > 2 {
		mod = mod[1 : len(mod)-1]
	}
	return strings.TrimSpace(mod)
}

func mergeImportMatch(existing []ImportMatch, incoming ImportMatch) []ImportMatch {
	if incoming.Module == "" {
		return existing
	}
	for i := range existing {
		if existing[i].Module == incoming.Module {
			for _, b := range incoming.Bindings {
				seen := false
				for _, eb := range existing[i].Bindings {
					if eb == b {
						seen = true
						break
					}
				}
				if !seen {
					existing[i].Bindings = append(existing[i].Bindings, b)
				}
			}
			if len(incoming.Aliases) > 0 {
				if existing[i].Aliases == nil {
					existing[i].Aliases = make(map[string]string, len(incoming.Aliases))
				}
				for k, v := range incoming.Aliases {
					existing[i].Aliases[k] = v
				}
			}
			if !incoming.Blank {
				existing[i].Blank = false
			}
			if incoming.Dot {
				existing[i].Dot = true
			}
			return existing
		}
	}
	return append(existing, incoming)
}

func (w *worker) cachedNodeTypeName(ctx context.Context, lang string, nodePtr uint64) string {
	if w.nodeType == nil {
		return ""
	}
	res, err := w.nodeType.Call(ctx, nodePtr)
	if err != nil || len(res) == 0 {
		return ""
	}
	strPtr := uint32(res[0])
	if strPtr == 0 {
		return ""
	}
	byLang := w.nodeTypeNames[lang]
	if byLang == nil {
		byLang = make(map[uint32]string, 64)
		w.nodeTypeNames[lang] = byLang
	}
	if name, ok := byLang[strPtr]; ok {
		return name
	}
	name := w.readCString(strPtr)
	byLang[strPtr] = name
	return name
}

type astWalkFrame struct {
	node          [24]byte
	parentKind    string
	inExport      bool
	inFuncOrClass bool
	inInterface   bool
	inTemplateTag bool
	cppAccess     string
	rubyPriv      bool
	leanPriv      bool
}

func (w *worker) walkASTForRefsAndVisibility(
	ctx context.Context,
	lang string,
	source []byte,
	symbols []SymbolMatch,
	symbolSpans []byteSpan,
	refSet map[string]bool,
) {
	if w.walkCurMem == 0 || w.walkChildMem == 0 || w.nodeNamedChildCount == nil || w.nodeNamedChild == nil || w.nodeType == nil {
		return
	}

	rootBytes, ok := w.envMod.Memory().Read(uint32(w.nodeMem), 24)
	if !ok {
		return
	}
	var rootNode [24]byte
	copy(rootNode[:], rootBytes)

	spanToSymIdxs := make(map[byteSpan][]int, len(symbolSpans))
	for i, sp := range symbolSpans {
		if i < len(symbols) {
			spanToSymIdxs[sp] = append(spanToSymIdxs[sp], i)
		}
	}

	localExportedNames := make(map[string]bool)
	stack := make([]astWalkFrame, 1, 64)
	stack[0] = astWalkFrame{
		node:      rootNode,
		cppAccess: "public",
	}

	const maxASTWalkNodes = 60000
	visited := 0

	for len(stack) > 0 && visited < maxASTWalkNodes {
		visited++
		frame := stack[len(stack)-1]
		stack = stack[:len(stack)-1]

		if !w.envMod.Memory().Write(uint32(w.walkCurMem), frame.node[:]) {
			continue
		}
		nodeType := w.cachedNodeTypeName(ctx, lang, w.walkCurMem)
		if nodeType == "" || isCommentNodeType(nodeType) {
			continue
		}

		// Skip pure literal/comment subtrees for referenced constant extraction, while
		// still inspecting interpolatable strings solely through their interpolation expressions.
		if isPureSkippedLiteralSubtree(nodeType) {
			continue
		}

		sbRes, err1 := w.nodeStartByte.Call(ctx, w.walkCurMem)
		ebRes, err2 := w.nodeEndByte.Call(ctx, w.walkCurMem)
		if err1 != nil || err2 != nil || len(sbRes) == 0 || len(ebRes) == 0 {
			continue
		}
		sb := uint32(sbRes[0])
		eb := uint32(ebRes[0])

		cntRes, err := w.nodeNamedChildCount.Call(ctx, w.walkCurMem)
		if err != nil || len(cntRes) == 0 {
			continue
		}
		namedCount := int(cntRes[0])

		// Collect code-node capitalized identifier references from AST leaves only.
		if namedCount == 0 && int(eb) <= len(source) && sb < eb && isCodeIdentifierNodeType(lang, nodeType, frame.inTemplateTag) {
			tok := string(source[sb:eb])
			if isCapitalizedRefToken(tok) {
				refSet[tok] = true
			}
		}

		// Record local `export { A, B as C }` / `export default Foo` exports in JS/TS.
		isExportWrapper := false
		if (lang == "tsx" || lang == "javascript") && nodeType == "export_statement" {
			isExportWrapper = w.collectJSLocalExports(ctx, lang, w.walkCurMem, source, namedCount, localExportedNames)
		}

		// Resolve AST-based Exported status when visiting a matched symbol declaration node.
		// Skip body container nodes (e.g. Python `block` or Ruby `body_statement`) because
		// in indentation/keyword-delimited grammars a single-child body shares the exact [sb, eb] span of its child declaration.
		isBodyNode, _ := isBodyContainerNodeKind(nodeType)
		if !isBodyNode && nodeType != "body_statement" {
			if symIdxs, matched := spanToSymIdxs[byteSpan{start: sb, end: eb}]; matched {
				for _, idx := range symIdxs {
					if symbols[idx].Exported == nil {
						if expPtr := w.resolveASTSymbolExported(ctx, lang, nodeType, w.walkCurMem, namedCount, frame, source, symbols[idx]); expPtr != nil {
							symbols[idx].Exported = expPtr
						}
					}
				}
			}
		}

		if namedCount == 0 {
			continue
		}

		interpOnly := isInterpolatableStringNode(nodeType)
		nextInExport := frame.inExport && (nodeType == "lexical_declaration" || nodeType == "variable_declaration" || nodeType == "export_statement")
		if isExportWrapper {
			nextInExport = true
		}

		nextInFuncOrClass := frame.inFuncOrClass
		if isNestedScopeBody(lang, frame.parentKind, nodeType) {
			nextInFuncOrClass = true
		}
		nextInInterface := frame.inInterface || nodeType == "interface_body"
		nextInTemplateTag := frame.inTemplateTag
		if (lang == "vue" || lang == "svelte") && (nodeType == "script_element" || nodeType == "style_element") {
			nextInTemplateTag = false
		} else if (lang == "vue" || lang == "svelte") && (nodeType == "start_tag" || nodeType == "self_closing_tag") {
			nextInTemplateTag = frame.parentKind != "script_element" && frame.parentKind != "style_element"
		}

		curCppAccess := frame.cppAccess
		if nodeType == "class_specifier" {
			curCppAccess = "private"
		} else if nodeType == "struct_specifier" {
			curCppAccess = "public"
		}
		curRubyPriv := frame.rubyPriv
		if nodeType == "body_statement" {
			curRubyPriv = false
		}
		nextLeanPriv := frame.leanPriv
		if lang == "lean" && nodeType == "declaration" {
			nextLeanPriv = false
			for _, tok := range w.collectChildTokens(ctx, lang, w.walkCurMem, namedCount, "decl_modifiers", source) {
				if tok == "private" {
					nextLeanPriv = true
					break
				}
			}
		}

		children := make([]astWalkFrame, 0, namedCount)
		for i := 0; i < namedCount; i++ {
			if _, err := w.nodeNamedChild.Call(ctx, w.walkChildMem, w.walkCurMem, uint64(i)); err != nil {
				continue
			}
			childKind := w.cachedNodeTypeName(ctx, lang, w.walkChildMem)
			if childKind == "" || isCommentNodeType(childKind) {
				continue
			}
			if interpOnly && !isInterpolationChildNode(childKind) {
				continue
			}
			if lang == "cpp" && nodeType == "field_declaration_list" && childKind == "access_specifier" {
				if csb, ceb, ok := w.readNodeByteSpan(ctx, w.walkChildMem); ok && int(ceb) <= len(source) && csb <= ceb {
					acc := strings.TrimSpace(strings.TrimSuffix(string(source[csb:ceb]), ":"))
					if acc == "public" || acc == "private" || acc == "protected" {
						curCppAccess = acc
					}
				}
				continue
			}
			if lang == "ruby" && nodeType == "body_statement" && childKind == "identifier" {
				if csb, ceb, ok := w.readNodeByteSpan(ctx, w.walkChildMem); ok && int(ceb) <= len(source) && csb <= ceb {
					kw := strings.TrimSpace(string(source[csb:ceb]))
					switch kw {
					case "private", "protected":
						curRubyPriv = true
					case "public":
						curRubyPriv = false
					}
				}
			}

			cBytes, ok := w.envMod.Memory().Read(uint32(w.walkChildMem), 24)
			if !ok {
				continue
			}
			var childNode [24]byte
			copy(childNode[:], cBytes)

			childRubyPriv := curRubyPriv
			if lang == "ruby" && nodeType == "argument_list" && frame.parentKind == "call" {
				if frame.rubyPriv {
					childRubyPriv = true
				}
			}
			if lang == "ruby" && childKind == "call" {
				if csb, ceb, ok := w.readNodeByteSpan(ctx, w.walkChildMem); ok && int(ceb) <= len(source) && csb <= ceb {
					callTxt := strings.TrimSpace(string(source[csb:ceb]))
					if strings.HasPrefix(callTxt, "private ") || strings.HasPrefix(callTxt, "protected ") {
						childRubyPriv = true
					}
				}
			}

			children = append(children, astWalkFrame{
				node:          childNode,
				parentKind:    nodeType,
				inExport:      nextInExport,
				inFuncOrClass: nextInFuncOrClass,
				inInterface:   nextInInterface,
				inTemplateTag: nextInTemplateTag,
				cppAccess:     curCppAccess,
				rubyPriv:      childRubyPriv,
				leanPriv:      nextLeanPriv,
			})
		}

		// Push in reverse order so left-to-right source traversal order is preserved.
		for i := len(children) - 1; i >= 0; i-- {
			stack = append(stack, children[i])
		}
	}

	if (lang == "tsx" || lang == "javascript") && len(localExportedNames) > 0 {
		for i := range symbols {
			if localExportedNames[symbols[i].Name] && !symbols[i].IsMethod {
				t := true
				symbols[i].Exported = &t
			}
		}
	}
}

func (w *worker) readNodeByteSpan(ctx context.Context, nodePtr uint64) (uint32, uint32, bool) {
	sbRes, err1 := w.nodeStartByte.Call(ctx, nodePtr)
	ebRes, err2 := w.nodeEndByte.Call(ctx, nodePtr)
	if err1 != nil || err2 != nil || len(sbRes) == 0 || len(ebRes) == 0 {
		return 0, 0, false
	}
	return uint32(sbRes[0]), uint32(ebRes[0]), true
}

func (w *worker) collectJSLocalExports(ctx context.Context, lang string, exportMem uint64, source []byte, namedCount int, out map[string]bool) bool {
	hasSource := false
	hasDecl := false
	hasExportClause := false
	var clauseSpecNames []string
	var bareIdent string

	specPtr, err := wasmMalloc(ctx, w.malloc, 64)
	if err != nil {
		return false
	}
	defer w.free.Call(ctx, specPtr)
	specNode := specPtr
	identNode := specPtr + 32

	for i := 0; i < namedCount; i++ {
		if _, err := w.nodeNamedChild.Call(ctx, w.walkChildMem, exportMem, uint64(i)); err != nil {
			continue
		}
		ck := w.cachedNodeTypeName(ctx, lang, w.walkChildMem)
		switch ck {
		case "string":
			hasSource = true
		case "function_declaration", "class_declaration", "interface_declaration", "type_alias_declaration", "enum_declaration", "lexical_declaration", "variable_declaration":
			hasDecl = true
		case "export_clause":
			hasExportClause = true
			specCntRes, err := w.nodeNamedChildCount.Call(ctx, w.walkChildMem)
			if err == nil && len(specCntRes) > 0 {
				for j := 0; j < int(specCntRes[0]); j++ {
					if _, err := w.nodeNamedChild.Call(ctx, specNode, w.walkChildMem, uint64(j)); err != nil {
						continue
					}
					if w.cachedNodeTypeName(ctx, lang, specNode) == "export_specifier" {
						if _, err := w.nodeNamedChild.Call(ctx, identNode, specNode, 0); err == nil {
							if csb, ceb, ok := w.readNodeByteSpan(ctx, identNode); ok && int(ceb) <= len(source) && csb < ceb {
								clauseSpecNames = append(clauseSpecNames, strings.TrimSpace(string(source[csb:ceb])))
							}
						}
					}
				}
			}
		case "identifier":
			if csb, ceb, ok := w.readNodeByteSpan(ctx, w.walkChildMem); ok && int(ceb) <= len(source) && csb < ceb {
				bareIdent = strings.TrimSpace(string(source[csb:ceb]))
			}
		}
	}

	if hasSource {
		return false
	}
	if hasExportClause {
		for _, n := range clauseSpecNames {
			if n != "" {
				out[n] = true
			}
		}
	}
	if !hasDecl && bareIdent != "" {
		out[bareIdent] = true
	}
	return hasDecl || (!hasExportClause && bareIdent == "")
}

func (w *worker) resolveASTSymbolExported(
	ctx context.Context,
	lang, nodeType string,
	nodeMem uint64,
	namedCount int,
	frame astWalkFrame,
	source []byte,
	sym SymbolMatch,
) *bool {
	boolPtr := func(v bool) *bool { return &v }

	switch lang {
	case "go":
		r := []rune(sym.Name)
		return boolPtr(len(r) > 0 && unicode.IsUpper(r[0]))
	case "tsx", "javascript":
		return boolPtr(frame.inExport)
	case "rust":
		return boolPtr(w.hasNamedChildOfType(ctx, lang, nodeMem, namedCount, "visibility_modifier"))
	case "python", "mojo":
		return boolPtr(!frame.inFuncOrClass && !strings.HasPrefix(sym.Name, "_"))
	case "lean":
		return boolPtr(!frame.leanPriv)
	case "ruby":
		return boolPtr(!frame.rubyPriv && !strings.HasPrefix(sym.Name, "_"))
	case "dart":
		return boolPtr(!strings.HasPrefix(sym.Name, "_"))
	case "lua":
		return boolPtr(nodeType != "local_function_definition_statement")
	case "elixir", "clojure":
		return boolPtr(true)
	case "zig":
		allCntRes, err := w.nodeChildCount.Call(ctx, nodeMem)
		if err == nil && len(allCntRes) > 0 {
			for i := 0; i < int(allCntRes[0]); i++ {
				if _, err := w.nodeChild.Call(ctx, w.walkChildMem, nodeMem, uint64(i)); err == nil {
					if w.cachedNodeTypeName(ctx, lang, w.walkChildMem) == "pub" {
						return boolPtr(true)
					}
				}
			}
		}
		return boolPtr(false)
	case "java":
		if frame.inInterface {
			return boolPtr(true)
		}
		mods := w.collectChildTokens(ctx, lang, nodeMem, namedCount, "modifiers", source)
		for _, tok := range mods {
			if tok == "public" {
				return boolPtr(true)
			}
			if tok == "private" || tok == "protected" {
				return boolPtr(false)
			}
		}
		return boolPtr(false)
	case "csharp":
		if nodeType == "local_function_statement" {
			return boolPtr(false)
		}
		mods := w.collectChildTokens(ctx, lang, nodeMem, namedCount, "modifier", source)
		for _, tok := range mods {
			if tok == "public" {
				return boolPtr(true)
			}
			if tok == "private" || tok == "protected" || tok == "internal" {
				return boolPtr(false)
			}
		}
		return boolPtr(false)
	case "kotlin":
		if frame.inFuncOrClass {
			return boolPtr(false)
		}
		mods := w.collectChildTokens(ctx, lang, nodeMem, namedCount, "modifiers", source)
		for _, tok := range mods {
			if tok == "private" || tok == "protected" || tok == "internal" {
				return boolPtr(false)
			}
		}
		return boolPtr(true)
	case "swift":
		if frame.inFuncOrClass {
			return boolPtr(false)
		}
		mods := w.collectChildTokens(ctx, lang, nodeMem, namedCount, "modifiers", source)
		for _, tok := range mods {
			if tok == "private" || tok == "fileprivate" {
				return boolPtr(false)
			}
		}
		return boolPtr(true)
	case "php":
		mods := w.collectChildTokens(ctx, lang, nodeMem, namedCount, "visibility_modifier", source)
		for _, tok := range mods {
			if tok == "private" || tok == "protected" {
				return boolPtr(false)
			}
			if tok == "public" {
				return boolPtr(true)
			}
		}
		return boolPtr(!frame.inFuncOrClass)
	case "scala":
		if frame.inFuncOrClass {
			return boolPtr(false)
		}
		mods := w.collectChildTokens(ctx, lang, nodeMem, namedCount, "modifiers", source)
		for _, tok := range mods {
			if strings.HasPrefix(tok, "private") || strings.HasPrefix(tok, "protected") {
				return boolPtr(false)
			}
		}
		return boolPtr(true)
	case "c", "cpp":
		mods := w.collectChildTokens(ctx, lang, nodeMem, namedCount, "storage_class_specifier", source)
		for _, tok := range mods {
			if tok == "static" {
				return boolPtr(false)
			}
		}
		if frame.parentKind == "field_declaration_list" {
			return boolPtr(frame.cppAccess == "public")
		}
		return boolPtr(true)
	default:
		return nil
	}
}

func (w *worker) hasNamedChildOfType(ctx context.Context, lang string, nodeMem uint64, namedCount int, targetType string) bool {
	for i := 0; i < namedCount; i++ {
		if _, err := w.nodeNamedChild.Call(ctx, w.walkChildMem, nodeMem, uint64(i)); err == nil {
			if w.cachedNodeTypeName(ctx, lang, w.walkChildMem) == targetType {
				return true
			}
		}
	}
	return false
}

func (w *worker) collectChildTokens(ctx context.Context, lang string, nodeMem uint64, namedCount int, childType string, source []byte) []string {
	var tokens []string
	for i := 0; i < namedCount; i++ {
		if _, err := w.nodeNamedChild.Call(ctx, w.walkChildMem, nodeMem, uint64(i)); err != nil {
			continue
		}
		if w.cachedNodeTypeName(ctx, lang, w.walkChildMem) == childType {
			if csb, ceb, ok := w.readNodeByteSpan(ctx, w.walkChildMem); ok && int(ceb) <= len(source) && csb < ceb {
				for _, f := range strings.Fields(string(source[csb:ceb])) {
					if !strings.HasPrefix(f, "@") {
						tokens = append(tokens, f)
					}
				}
			}
		}
	}
	return tokens
}

func isCommentNodeType(kind string) bool {
	return strings.Contains(kind, "comment")
}

func isPureSkippedLiteralSubtree(kind string) bool {
	switch kind {
	case "string_content", "string_fragment", "line_str_text", "escape_sequence",
		"quoted_content", "raw_text", "heredoc_body", "char_literal",
		"character_literal", "rune_literal", "regex", "regex_pattern", "regex_lit",
		"system_lib_string", "interpreted_string_literal", "raw_string_literal",
		"verbatim_string_literal", "str_lit", "kwd_lit", "atom",
		"attribute_value", "text", "number_literal", "integer_literal",
		"float_literal", "decimal_integer_literal", "hex_integer_literal":
		return true
	default:
		return false
	}
}

func isInterpolatableStringNode(kind string) bool {
	switch kind {
	case "string", "string_literal", "template_string", "line_string_literal",
		"multi_line_string_literal", "encapsed_string", "interpolated_string_expression",
		"heredoc", "interpolated_string", "sigil", "charlist":
		return true
	default:
		return false
	}
}

func isInterpolationChildNode(kind string) bool {
	switch kind {
	case "interpolation", "template_substitution", "interpolated_expression",
		"interpolated_identifier", "string_interpolation", "expression",
		"variable_name", "member_access_expression", "subscript_expression":
		return true
	default:
		return false
	}
}

func isCodeIdentifierNodeType(lang, kind string, inTemplateTag bool) bool {
	switch kind {
	case "identifier", "type_identifier", "field_identifier", "property_identifier",
		"shorthand_property_identifier", "shorthand_property_identifier_pattern",
		"namespace_identifier", "simple_identifier", "constant", "name",
		"alias", "sym_name", "sym_ns":
		return true
	case "tag_name":
		return (lang == "vue" || lang == "svelte") && inTemplateTag
	default:
		return false
	}
}

func isNestedScopeBody(lang, parentKind, nodeType string) bool {
	switch lang {
	case "python", "mojo":
		return nodeType == "block" && (parentKind == "function_definition" ||
			parentKind == "class_definition" ||
			parentKind == "trait_definition" ||
			parentKind == "enum_definition" ||
			parentKind == "extension_definition")
	case "kotlin", "swift", "php", "scala":
		return nodeType == "function_body" || nodeType == "block" || nodeType == "compound_statement"
	default:
		return false
	}
}

func isCapitalizedRefToken(s string) bool {
	if len(s) < 3 {
		return false
	}
	if s[0] < 'A' || s[0] > 'Z' {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_') {
			return false
		}
	}
	return true
}

func isRustWhitespaceOrComment(gap []byte) bool {
	i := 0
	for i < len(gap) {
		c := gap[i]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			i++
			continue
		}
		if c == '/' && i+1 < len(gap) && gap[i+1] == '/' {
			i += 2
			for i < len(gap) && gap[i] != '\n' {
				i++
			}
			continue
		}
		if c == '/' && i+1 < len(gap) && gap[i+1] == '*' {
			i += 2
			depth := 1
			for i+1 < len(gap) && depth > 0 {
				if gap[i] == '/' && gap[i+1] == '*' {
					depth++
					i += 2
				} else if gap[i] == '*' && gap[i+1] == '/' {
					depth--
					i += 2
				} else {
					i++
				}
			}
			if depth > 0 {
				return false
			}
			continue
		}
		return false
	}
	return true
}

func isRustCfgTestAttr(attrText string) bool {
	compact := strings.Join(strings.Fields(attrText), "")
	return strings.Contains(compact, "cfg(test)") ||
		strings.Contains(compact, "cfg(all(test,") ||
		strings.Contains(compact, ",test))") ||
		strings.Contains(compact, "cfg(any(test,")
}

func isRustTestFnAttr(attrText string) bool {
	compact := strings.Join(strings.Fields(attrText), "")
	if !strings.HasPrefix(compact, "#[") || !strings.HasSuffix(compact, "]") {
		return false
	}
	inner := compact[2 : len(compact)-1]
	if idx := strings.IndexByte(inner, '('); idx >= 0 {
		inner = inner[:idx]
	}
	return inner == "test" ||
		strings.HasSuffix(inner, "::test") ||
		inner == "rstest" ||
		strings.HasSuffix(inner, "::rstest") ||
		inner == "test_case" ||
		strings.HasSuffix(inner, "::test_case") ||
		inner == "traced_test" ||
		strings.HasSuffix(inner, "::traced_test")
}

func isSimpleASTQualifier(s string) bool {
	if s == "" {
		return false
	}
	for _, seg := range strings.Split(s, "::") {
		if !isSimpleASTIdentifier(seg) {
			return false
		}
	}
	return true
}

func isSimpleASTIdentifier(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isAlpha := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
		isNum := c >= '0' && c <= '9'
		if i == 0 && !isAlpha {
			return false
		}
		if !isAlpha && !isNum {
			return false
		}
	}
	return true
}

type lineIndex struct {
	lineStarts []int
}

func newLineIndex(content []byte) *lineIndex {
	starts := []int{0}
	for i, b := range content {
		if b == '\n' {
			starts = append(starts, i+1)
		}
	}
	return &lineIndex{lineStarts: starts}
}

func (idx *lineIndex) getPosition(offset int) (line int, col int) {
	if offset < 0 {
		return 1, 0
	}
	i := sort.Search(len(idx.lineStarts), func(i int) bool {
		return idx.lineStarts[i] > offset
	}) - 1
	if i < 0 {
		i = 0
	}
	line = i + 1
	col = offset - idx.lineStarts[i]
	return line, col
}
