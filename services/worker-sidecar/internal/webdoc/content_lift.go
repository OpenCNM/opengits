package webdoc

import (
	"context"
	"regexp"
	"strconv"
	"strings"

	"github.com/JohannesKaufmann/html-to-markdown/v2/converter"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

type liftContextKey struct{}

type liftStore struct {
	blocks []string
}

func (s *liftStore) add(mdx string) int {
	id := len(s.blocks)
	s.blocks = append(s.blocks, mdx)
	return id
}

func withLiftStore(ctx context.Context, s *liftStore) context.Context {
	return context.WithValue(ctx, liftContextKey{}, s)
}

func getLiftStore(ctx context.Context) *liftStore {
	if s, ok := ctx.Value(liftContextKey{}).(*liftStore); ok {
		return s
	}
	return nil
}

func RegisterWebDocLiftPlugin() converter.Plugin {
	return &webDocLiftPlugin{}
}

type webDocLiftPlugin struct{}

func (p *webDocLiftPlugin) Name() string {
	return "opengits-webdoc-lift"
}

func (p *webDocLiftPlugin) Init(conv *converter.Converter) error {
	conv.Register.RendererFor("opengits-lift", converter.TagTypeBlock, func(ctx converter.Context, w converter.Writer, n *html.Node) converter.RenderStatus {
		store := getLiftStore(ctx)
		if store == nil {
			return converter.RenderTryNext
		}
		idStr := getNodeAttr(n, "data-lift-id")
		id, err := strconv.Atoi(strings.TrimSpace(idStr))
		if err != nil || id < 0 || id >= len(store.blocks) {
			return converter.RenderSuccess
		}
		_, _ = w.WriteString("\n\n")
		_, _ = w.WriteString(store.blocks[id])
		_, _ = w.WriteString("\n\n")
		return converter.RenderSuccess
	}, converter.PriorityEarly)
	return nil
}

var (
	reCardConservationTokens = regexp.MustCompile("(?m)(?:^[ \\t]*>[ \\t]?|`+|\\s*·\\s*|\\*\\*|\\[|\\]|\\\\)")
	reSpaceUnit              = regexp.MustCompile(`\s+`)
)

func ConvertHTMLToMarkdown(rawHTML string, pageURL string) (markdown string, title string, headings []FastPathHeading, tel ContentLiftTelemetry, ok bool) {
	if strings.TrimSpace(rawHTML) == "" {
		return "", "", nil, tel, false
	}
	doc, err := html.Parse(strings.NewReader(rawHTML))
	if err != nil {
		return "", "", nil, tel, false
	}
	return ConvertParsedDocToMarkdown(doc, pageURL)
}

func ConvertParsedDocToMarkdown(doc *html.Node, pageURL string) (markdown string, title string, headings []FastPathHeading, tel ContentLiftTelemetry, ok bool) {
	if doc == nil {
		return "", "", nil, tel, false
	}
	contentNode := findMainContentNode(doc)
	if contentNode == nil {
		body := findFirstElementByTag(doc, "body")
		if body == nil {
			return "", "", nil, tel, false
		}
		bodyText := strings.TrimSpace(extractNodeText(body))
		if len(bodyText) < bodyFallbackMinChars {
			return "", "", nil, tel, false
		}
		contentNode = body
	}

	tel.PagesScanned = 1
	cleanContentNodeWithContext(contentNode, pageURL, &tel)
	injectScriptAwareSpacing(contentNode)

	title = ExtractWebPageTitle(doc, contentNode)
	headings = extractHeadingsFromNode(contentNode)
	if (title == "" || title == "Untitled") && len(headings) > 0 && headings[0].Text != "" {
		title = headings[0].Text
	}

	renderedHTML := renderNodeHTML(contentNode)
	if len(strings.TrimSpace(renderedHTML)) < htmlMinChars {
		return "", title, headings, tel, false
	}

	markdown = convertContentNodeWithLift(contentNode, pageURL, &tel)
	if len(strings.TrimSpace(markdown)) < markdownMinChars {
		return "", title, headings, tel, false
	}
	return markdown, title, headings, tel, true
}

func convertContentNodeWithLift(contentNode *html.Node, pageURL string, tel *ContentLiftTelemetry) string {
	store := &liftStore{}
	applyDOMContentLifting(contentNode, pageURL, store, tel)
	return strings.TrimSpace(renderNodeWithLiftStore(contentNode, store))
}

func renderNodeWithLiftStore(n *html.Node, store *liftStore) string {
	if n == nil {
		return ""
	}
	ctx := withLiftStore(context.Background(), store)
	mdConverterMu.Lock()
	out, err := getMDConverter().ConvertNode(n, converter.WithContext(ctx))
	mdConverterMu.Unlock()
	if err != nil {
		return strings.TrimSpace(extractNodeText(n))
	}
	return strings.TrimSpace(string(out))
}

func renderChildListToMarkdown(nodes []*html.Node, store *liftStore) string {
	if len(nodes) == 0 {
		return ""
	}
	wrapper := &html.Node{
		Type:     html.ElementNode,
		Data:     "div",
		DataAtom: atom.Div,
	}
	for _, n := range nodes {
		if n != nil {
			wrapper.AppendChild(cloneHTMLNode(n))
		}
	}
	return strings.TrimSpace(renderNodeWithLiftStore(wrapper, store))
}

func cloneHTMLNode(n *html.Node) *html.Node {
	if n == nil {
		return nil
	}
	cp := &html.Node{
		Type:      n.Type,
		DataAtom:  n.DataAtom,
		Data:      n.Data,
		Namespace: n.Namespace,
		Attr:      append([]html.Attribute(nil), n.Attr...),
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		cp.AppendChild(cloneHTMLNode(c))
	}
	return cp
}

func replaceNodeWithLift(target *html.Node, mdx string, store *liftStore) {
	if target == nil || target.Parent == nil {
		return
	}
	id := store.add(mdx)
	placeholder := &html.Node{
		Type: html.ElementNode,
		Data: "opengits-lift",
		Attr: []html.Attribute{{Key: "data-lift-id", Val: strconv.Itoa(id)}},
	}
	target.Parent.InsertBefore(placeholder, target)
	target.Parent.RemoveChild(target)
}
