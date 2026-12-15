package treesitter

import (
	"bytes"
	"context"
	"fmt"
	"strings"
)

// OutlineChild is a syntactically atomic AST node inside a function/method or type-container body.
type OutlineChild struct {
	Kind      string
	StartLine int // 1-based line inside the input snippet
	EndLine   int // 1-based inclusive line inside the input snippet
	IsComment bool
	IsAttr    bool
	IsControl bool
}

// SymbolOutline describes the real Tree-sitter AST container boundaries and direct children of a symbol.
type SymbolOutline struct {
	IsTypeContainer bool
	BodyStartLine   int
	BodyEndLine     int
	HasSyntaxError  bool
	Children        []OutlineChild
}

// ExtractSymbolOutline parses a symbol snippet with Tree-sitter and returns exact AST child spans
// for its body container so semantic folding never splits multi-line statements or signatures.
func (e *Engine) ExtractSymbolOutline(ctx context.Context, lang string, source []byte) (*SymbolOutline, error) {
	if len(source) == 0 {
		return nil, nil
	}
	w, err := e.acquireWorker(ctx)
	if err != nil {
		return nil, err
	}
	defer e.releaseWorker(w)
	return w.extractSymbolOutline(ctx, lang, source)
}

// HasSyntaxError reports whether Tree-sitter detects any ERROR or MISSING node when parsing source.
func (e *Engine) HasSyntaxError(ctx context.Context, lang string, source []byte) (bool, error) {
	if len(source) == 0 {
		return false, nil
	}
	w, err := e.acquireWorker(ctx)
	if err != nil {
		return false, err
	}
	defer e.releaseWorker(w)
	return w.hasSyntaxError(ctx, lang, source)
}

func wrapSnippetForParse(canonicalLang string, source []byte) ([]byte, int) {
	trimmed := bytes.TrimSpace(source)
	switch canonicalLang {
	case "go":
		if !bytes.HasPrefix(trimmed, []byte("package ")) {
			wrapped := make([]byte, 0, len(source)+11)
			wrapped = append(wrapped, "package p\n"...)
			wrapped = append(wrapped, source...)
			if len(wrapped) == 0 || wrapped[len(wrapped)-1] != '\n' {
				wrapped = append(wrapped, '\n')
			}
			return wrapped, 1
		}
		if len(source) > 0 && source[len(source)-1] != '\n' {
			wrapped := make([]byte, len(source)+1)
			copy(wrapped, source)
			wrapped[len(source)] = '\n'
			return wrapped, 0
		}
	case "python", "mojo":
		dedented := dedentPythonSnippet(string(source))
		return []byte(dedented), 0
	}
	return source, 0
}

func dedentPythonSnippet(src string) string {
	lines := strings.Split(src, "\n")
	minIndent := -1
	for _, l := range lines {
		if strings.TrimSpace(l) == "" {
			continue
		}
		ind := len(l) - len(strings.TrimLeft(l, " "))
		if minIndent < 0 || ind < minIndent {
			minIndent = ind
		}
	}
	if minIndent <= 0 {
		return src
	}
	for i, l := range lines {
		if len(l) >= minIndent {
			lines[i] = l[minIndent:]
		}
	}
	return strings.Join(lines, "\n")
}

func (w *worker) readCString(ptr uint32) string {
	if ptr == 0 {
		return ""
	}
	var buf []byte
	const chunk = 256
	for {
		seg, ok := w.envMod.Memory().Read(ptr, chunk)
		if !ok || len(seg) == 0 {
			memSize := w.envMod.Memory().Size()
			if rem := int(memSize - ptr); rem > 0 {
				seg, ok = w.envMod.Memory().Read(ptr, uint32(rem))
			}
			if !ok || len(seg) == 0 {
				break
			}
		}
		if nul := bytes.IndexByte(seg, 0); nul >= 0 {
			buf = append(buf, seg[:nul]...)
			break
		}
		buf = append(buf, seg...)
		ptr += uint32(len(seg))
		if uint32(len(seg)) < chunk {
			break
		}
	}
	return string(buf)
}

func (w *worker) nodeTypeName(ctx context.Context, nodePtr uint64) string {
	if w.nodeType == nil {
		return ""
	}
	res, err := w.nodeType.Call(ctx, nodePtr)
	if err != nil || len(res) == 0 {
		return ""
	}
	return w.readCString(uint32(res[0]))
}

func (w *worker) parseTreeSExpHasError(ctx context.Context, nodePtr uint64) bool {
	if w.nodeString == nil {
		return false
	}
	strRes, err := w.nodeString.Call(ctx, nodePtr)
	if err != nil || len(strRes) == 0 || strRes[0] == 0 {
		return false
	}
	ptr := uint32(strRes[0])
	defer w.free.Call(ctx, uint64(ptr))
	sexp := w.readCString(ptr)
	return strings.Contains(sexp, "(ERROR") || strings.Contains(sexp, "(MISSING")
}

func (w *worker) parseIntoRoot(ctx context.Context, langPtr uint64, src []byte) (uint64, error) {
	setRes, err := w.parserSetLang.Call(ctx, w.parserPtr, langPtr)
	if err != nil || setRes[0] == 0 {
		return 0, fmt.Errorf("failed to set language on parser: %w", err)
	}
	codePtr, err := wasmMalloc(ctx, w.malloc, uint64(len(src)+1))
	if err != nil {
		return 0, err
	}
	defer w.free.Call(ctx, codePtr)
	if err := w.writeSourceNul(uint32(codePtr), src); err != nil {
		return 0, err
	}
	pRes, err := w.parserParse.Call(ctx, w.parserPtr, 0, codePtr, uint64(len(src)))
	if err != nil || pRes[0] == 0 {
		return 0, fmt.Errorf("parse failed")
	}
	treePtr := pRes[0]
	if _, err := w.treeRootNode.Call(ctx, w.nodeMem, treePtr); err != nil {
		_, _ = w.free.Call(ctx, treePtr)
		return 0, err
	}
	return treePtr, nil
}

func (w *worker) hasSyntaxError(ctx context.Context, lang string, source []byte) (bool, error) {
	w.parseCount++
	canonicalLang := CanonicalLanguage(lang)
	langPtr, err := w.ensureLanguage(canonicalLang)
	if err != nil {
		return false, err
	}
	wrapped, _ := wrapSnippetForParse(canonicalLang, source)
	treePtr, err := w.parseIntoRoot(ctx, langPtr, wrapped)
	if err != nil {
		return true, err
	}
	hasErr := w.parseTreeSExpHasError(ctx, w.nodeMem)
	_, _ = w.free.Call(ctx, treePtr)

	// Retry bare JS/TS class methods wrapped in a dummy class before declaring a syntax error.
	if hasErr && (canonicalLang == "tsx" || canonicalLang == "typescript" || canonicalLang == "javascript") {
		clsWrapped := append([]byte("class _C {\n"), source...)
		clsWrapped = append(clsWrapped, "\n}"...)
		if tp2, err2 := w.parseIntoRoot(ctx, langPtr, clsWrapped); err2 == nil {
			hasErr = w.parseTreeSExpHasError(ctx, w.nodeMem)
			_, _ = w.free.Call(ctx, tp2)
		}
	}
	return hasErr, nil
}

func isBodyContainerNodeKind(kind string) (isBody bool, isType bool) {
	switch kind {
	case "field_declaration_list", "enum_variant_list", "class_body", "interface_body", "object_type",
		"declaration_list", "contract_body", "template_body", "message_body", "enum_body", "binding_set":
		return true, true
	case "block", "statement_block", "compound_statement", "function_body", "suite", "do_block":
		return true, false
	default:
		return false, false
	}
}

func isASTCommentKind(kind string) bool {
	return strings.Contains(kind, "comment")
}

// Matches declaration-attached metadata across Tree-sitter grammars (Rust attribute_item,
// Dart/Java/Kotlin annotation & marker_annotation, C# attribute_list, PHP attribute_group, Python/TS decorator).
func isASTAttrKind(kind string) bool {
	return kind == "annotation" || strings.HasSuffix(kind, "_annotation") ||
		kind == "decorator" || strings.HasSuffix(kind, "_decorator") ||
		kind == "attribute" || strings.HasSuffix(kind, "_attribute") ||
		strings.HasPrefix(kind, "attribute_") || strings.HasSuffix(kind, "_attribute_item")
}

// Body-only AST nodes that cannot stand as independent members inside a type/class body
// and therefore attach to the immediately preceding declaration header.
func isOrphanMemberBodyKind(kind string) bool {
	return kind == "function_body" || kind == "native_function_body"
}

func isASTControlKind(kind string) bool {
	switch kind {
	case "loop_expression", "while_expression", "for_expression", "match_expression",
		"for_statement", "while_statement", "for_in_statement", "switch_statement",
		"expression_switch_statement", "type_switch_statement", "select_statement",
		"match_statement", "try_statement":
		return true
	default:
		return false
	}
}

func (w *worker) extractSymbolOutline(ctx context.Context, lang string, source []byte) (*SymbolOutline, error) {
	if w.nodeNamedChildCount == nil || w.nodeNamedChild == nil || w.nodeType == nil {
		return nil, fmt.Errorf("tree-sitter child navigation exports unavailable")
	}
	w.parseCount++
	canonicalLang := CanonicalLanguage(lang)
	langPtr, err := w.ensureLanguage(canonicalLang)
	if err != nil {
		return nil, err
	}

	wrapped, lineOffset := wrapSnippetForParse(canonicalLang, source)
	treePtr, err := w.parseIntoRoot(ctx, langPtr, wrapped)
	if err != nil {
		return nil, err
	}
	hasErr := w.parseTreeSExpHasError(ctx, w.nodeMem)

	// Retry bare JS/TS class methods wrapped in a dummy class.
	if hasErr && (canonicalLang == "tsx" || canonicalLang == "typescript" || canonicalLang == "javascript") {
		clsWrapped := append([]byte("class _C {\n"), source...)
		clsWrapped = append(clsWrapped, "\n}"...)
		if tp2, err2 := w.parseIntoRoot(ctx, langPtr, clsWrapped); err2 == nil {
			if !w.parseTreeSExpHasError(ctx, w.nodeMem) {
				_, _ = w.free.Call(ctx, treePtr)
				treePtr = tp2
				wrapped = clsWrapped
				lineOffset = 1
				hasErr = false
			} else {
				_, _ = w.free.Call(ctx, tp2)
				// Restore root node of original treePtr.
				_, _ = w.treeRootNode.Call(ctx, w.nodeMem, treePtr)
			}
		}
	}
	defer w.free.Call(ctx, treePtr)

	// Allocate scratch node slots for BFS traversal (each TSNode is 24 bytes in wasm32).
	const nodeStride = 32
	const maxQueueNodes = 64
	poolPtr, err := wasmMalloc(ctx, w.malloc, uint64(nodeStride*maxQueueNodes))
	if err != nil {
		return nil, err
	}
	defer w.free.Call(ctx, poolPtr)

	rootBytes, ok := w.envMod.Memory().Read(uint32(w.nodeMem), 24)
	if !ok {
		return nil, fmt.Errorf("failed to read root node")
	}
	if !w.envMod.Memory().Write(uint32(poolPtr), rootBytes) {
		return nil, fmt.Errorf("failed to copy root node")
	}

	type qEntry struct {
		slot  int
		depth int
	}
	queue := []qEntry{{slot: 0, depth: 0}}
	nextSlot := 1

	foundSlot := -1
	foundIsType := false
	isDeclContainer := false

	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		curPtr := poolPtr + uint64(cur.slot*nodeStride)
		kind := w.nodeTypeName(ctx, curPtr)

		if kind == "struct_item" || kind == "enum_item" || kind == "trait_item" ||
			kind == "struct_type" || kind == "interface_type" ||
			kind == "class_declaration" || kind == "interface_declaration" || kind == "type_alias_declaration" ||
			kind == "contract_declaration" || kind == "message" || kind == "enum" || kind == "service" ||
			kind == "class_definition" || kind == "trait_definition" || kind == "structure" {
			isDeclContainer = true
		}

		// Skip wrapper `class _C` body if we artificially wrapped a JS/TS method.
		if cur.depth > 0 {
			if isBody, isType := isBodyContainerNodeKind(kind); isBody {
				if !(lineOffset == 1 && (canonicalLang == "tsx" || canonicalLang == "typescript" || canonicalLang == "javascript") && kind == "class_body" && cur.depth <= 2) {
					foundSlot = cur.slot
					foundIsType = isType || isDeclContainer
					break
				}
			}
		}

		if cur.depth >= 5 {
			continue
		}
		cntRes, err := w.nodeNamedChildCount.Call(ctx, curPtr)
		if err != nil || len(cntRes) == 0 {
			continue
		}
		cnt := int(cntRes[0])
		for i := 0; i < cnt && nextSlot < maxQueueNodes; i++ {
			dstPtr := poolPtr + uint64(nextSlot*nodeStride)
			if _, err := w.nodeNamedChild.Call(ctx, dstPtr, curPtr, uint64(i)); err != nil {
				continue
			}
			queue = append(queue, qEntry{slot: nextSlot, depth: cur.depth + 1})
			nextSlot++
		}
	}

	if foundSlot < 0 {
		return &SymbolOutline{HasSyntaxError: hasErr}, nil
	}

	bodyPtr := poolPtr + uint64(foundSlot*nodeStride)
	lineIdx := newLineIndex(wrapped)
	bodyStartRes, _ := w.nodeStartByte.Call(ctx, bodyPtr)
	bodyEndRes, _ := w.nodeEndByte.Call(ctx, bodyPtr)
	bodyStartLine, _ := lineIdx.getPosition(int(bodyStartRes[0]))
	bodyEndByte := int(bodyEndRes[0])
	if bodyEndByte > int(bodyStartRes[0]) && bodyEndByte <= len(wrapped) && wrapped[bodyEndByte-1] == '\n' {
		bodyEndByte--
	}
	bodyEndLine, _ := lineIdx.getPosition(bodyEndByte)

	cntRes, err := w.nodeNamedChildCount.Call(ctx, bodyPtr)
	if err != nil || len(cntRes) == 0 {
		return nil, err
	}
	childCount := int(cntRes[0])

	childPtr, err := wasmMalloc(ctx, w.malloc, nodeStride)
	if err != nil {
		return nil, err
	}
	defer w.free.Call(ctx, childPtr)

	children := make([]OutlineChild, 0, childCount)
	for i := 0; i < childCount; i++ {
		if _, err := w.nodeNamedChild.Call(ctx, childPtr, bodyPtr, uint64(i)); err != nil {
			continue
		}
		sbRes, err1 := w.nodeStartByte.Call(ctx, childPtr)
		ebRes, err2 := w.nodeEndByte.Call(ctx, childPtr)
		if err1 != nil || err2 != nil || len(sbRes) == 0 || len(ebRes) == 0 {
			continue
		}
		sb := int(sbRes[0])
		eb := int(ebRes[0])
		if eb > sb && eb <= len(wrapped) && wrapped[eb-1] == '\n' {
			eb--
		}
		sLine, _ := lineIdx.getPosition(sb)
		eLine, _ := lineIdx.getPosition(eb)
		sLine -= lineOffset
		eLine -= lineOffset
		if sLine < 1 {
			sLine = 1
		}
		if eLine < sLine {
			eLine = sLine
		}
		rawKind := w.nodeTypeName(ctx, childPtr)
		cKind := rawKind
		if cKind == "expression_statement" {
			if innerCnt, err := w.nodeNamedChildCount.Call(ctx, childPtr); err == nil && len(innerCnt) > 0 && innerCnt[0] > 0 {
				if innerPtr, err := wasmMalloc(ctx, w.malloc, nodeStride); err == nil {
					if _, err := w.nodeNamedChild.Call(ctx, innerPtr, childPtr, 0); err == nil {
						if innerKind := w.nodeTypeName(ctx, innerPtr); innerKind != "" {
							cKind = innerKind
						}
					}
					_, _ = w.free.Call(ctx, innerPtr)
				}
			}
		}
		// Inside a type/class body, a sibling function_body cannot stand alone without its
		// preceding declaration header (e.g. Dart method_signature + function_body).
		if foundIsType && len(children) > 0 && isOrphanMemberBodyKind(rawKind) {
			prev := &children[len(children)-1]
			if !prev.IsComment && !prev.IsAttr {
				if eLine > prev.EndLine {
					prev.EndLine = eLine
				}
				continue
			}
		}
		children = append(children, OutlineChild{
			Kind:      cKind,
			StartLine: sLine,
			EndLine:   eLine,
			IsComment: isASTCommentKind(rawKind),
			IsAttr:    isASTAttrKind(rawKind),
			IsControl: isASTControlKind(cKind),
		})
	}

	return &SymbolOutline{
		IsTypeContainer: foundIsType,
		BodyStartLine:   max(1, bodyStartLine-lineOffset),
		BodyEndLine:     max(1, bodyEndLine-lineOffset),
		HasSyntaxError:  hasErr,
		Children:        children,
	}, nil
}
