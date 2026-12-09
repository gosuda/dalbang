package cdp

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"

	cdproto "github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/dom"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/cdproto/target"

	"gosuda.org/dalbang/internal/port"
)

// The functions a fill calls on the elements it found, in the adapter's
// isolated world, where the page's scripts cannot replace what they call.
// None returns what an element holds, so no value comes back over the
// connection. setValue masks the field on screen before the value enters
// it, as a password input is, so no screenshot shows a filled card number
// or address.
const (
	setValue = `function (value) {
	this.style.setProperty("-webkit-text-security", "disc", "important");
	this.value = value;
	this.dispatchEvent(new Event("input", {bubbles: true}));
	this.dispatchEvent(new Event("change", {bubbles: true}));
}`
	clearValue = `function () { this.value = ""; }`
	click      = `function () { this.click(); }`
	// documentOrigin reads no value: only where the element's document is.
	documentOrigin = `function () { return this.ownerDocument.defaultView?.origin ?? "null"; }`
)

// FillForm fills req's values into the page in front and submits it, as
// port.FormFiller says, when the tab shows req.Document. It finds every frame of the tab, the frames other
// processes render included, reads the origin of each element's own
// document, and binds each value to the element the check found, so a value
// never goes to an element of another document. A navigation of a
// frame it uses, or of the tab, from the moment it read the frames until the
// click aborts the fill.
func (b *browser) FillForm(ctx context.Context, req port.FillRequest) error {
	t, err := b.frontTab(ctx)
	if err != nil {
		return err
	}

	defer b.detach(ctx, t)

	fr := &frames{conn: b.conn}
	defer fr.stop()

	if err := fr.survey(ctx, t.session); err != nil {
		return err
	}

	if documentID(fr.main, fr.loaders[fr.main].loader) != req.Document {
		return fmt.Errorf("%w: the tab in front shows another document than the one the fill was asked to write into", port.ErrFillNavigated)
	}

	fields, err := fr.fields(ctx, req.Fields)
	if err != nil {
		return err
	}

	submit, err := fr.one(ctx, req.Submit)
	if err != nil {
		return err
	}

	for _, el := range append(slices.Clone(fields), submit) {
		origin, err := el.origin(ctx)
		if err != nil {
			return err
		}

		if !slices.Contains(req.Origins, port.Origin(origin)) {
			return port.ErrFillOrigin
		}
	}

	return fr.fillAndSubmit(ctx, req.Fields, fields, submit)
}

// fields returns the element each of values goes into, one its field
// FitsInto.
func (fr *frames) fields(ctx context.Context, values []port.FillField) ([]*element, error) {
	fields := make([]*element, len(values))

	for i, f := range values {
		el, err := fr.one(ctx, f.Selector)
		if err != nil {
			return nil, err
		}

		if !f.Field.FitsInto(el.target()) {
			return nil, fmt.Errorf("%w: %q names an element a %s does not go into", port.ErrFillTarget, f.Selector, f.Field)
		}

		fields[i] = el
	}

	return fields, nil
}

// fillAndSubmit fills each value into its element and clicks submit,
// unless a frame the fill uses navigated: then it clears what it filled.
func (fr *frames) fillAndSubmit(ctx context.Context, values []port.FillField, fields []*element, submit *element) error {
	var filled []*element

	for i, el := range fields {
		err := values[i].Value.Use(func(v []byte) error {
			arg, err := json.Marshal(string(v))
			defer clear(arg)

			if err != nil {
				return err
			}

			return el.call(ctx, setValue, &runtime.CallArgument{Value: arg})
		})
		if err != nil {
			return errors.Join(fmt.Errorf("cdp: fill field %d: %w", i+1, err), fr.unfill(ctx, filled))
		}

		filled = append(filled, el)
	}

	if fr.navigated(ctx, append(slices.Clone(fields), submit)) {
		return errors.Join(port.ErrFillNavigated, fr.unfill(ctx, filled))
	}

	if err := submit.call(ctx, click); err != nil {
		return errors.Join(fmt.Errorf("cdp: click the submit element: %w", err), fr.unfill(ctx, filled))
	}

	return nil
}

// unfill clears the elements filled so far, on whatever ended the fill.
func (fr *frames) unfill(ctx context.Context, filled []*element) error {
	ctx = context.WithoutCancel(ctx)

	var errs []error
	for _, el := range filled {
		errs = append(errs, el.call(ctx, clearValue))
	}

	return errors.Join(errs...)
}

// navigationEvents are the events that tell a frame started, was asked to
// start, or finished a navigation, was detached, or had its document
// replaced. Each names its frame.
var navigationEvents = []string{
	page.FrameRequestedNavigation.Method,
	page.FrameStartedNavigating.Method,
	page.FrameNavigated.Method,
	page.FrameDetached.Method,
	page.DocumentOpened.Method,
}

// frameEvent is the frame a navigation event names: as frameId, or as the
// id of its frame.
type frameEvent struct {
	FrameID cdproto.FrameID `json:"frameId"`
	Frame   *struct {
		ID cdproto.FrameID `json:"id"`
	} `json:"frame"`
}

func (e frameEvent) frame() cdproto.FrameID {
	if e.Frame != nil {
		return e.Frame.ID
	}

	return e.FrameID
}

// frames is every frame of one tab: the documents of each session that
// renders part of the tab, and the watch on their navigations.
type frames struct {
	conn *conn
	docs []*document
	// loaders is each frame's loader as survey found it; a frame that
	// navigates gets a new one.
	loaders map[cdproto.FrameID]frameAt
	// main is the tab's own frame, whose navigation aborts any fill.
	main     cdproto.FrameID
	watches  []<-chan jsontext.Value
	unwatch  []func()
	sessions []session
}

// frameAt is a frame as one session renders it.
type frameAt struct {
	session session
	loader  cdproto.LoaderID
}

// document is one frame's document in the session that renders it.
type document struct {
	session session
	frame   cdproto.FrameID
	root    cdproto.NodeID
	nodes   map[cdproto.NodeID]*cdproto.Node
	world   runtime.ExecutionContextID
}

// element is one element of a document, as the fill found it.
type element struct {
	doc  *document
	node *cdproto.Node
}

// survey reads every frame of the tab whose session is root: its own, and
// those of each frame another process renders, which auto-attach reaches as
// sessions of their own.
func (fr *frames) survey(ctx context.Context, root session) error {
	fr.loaders = map[cdproto.FrameID]frameAt{}

	for queue := []session{root}; len(queue) > 0; queue = queue[1:] {
		children, err := fr.read(ctx, queue[0], len(fr.sessions) == 0)
		if err != nil {
			return err
		}

		queue = append(queue, children...)
	}

	return nil
}

// read watches s's navigations, then reads its frames and documents, and
// returns the sessions of the frames it renders in other processes.
func (fr *frames) read(ctx context.Context, s session, isRoot bool) ([]session, error) {
	fr.sessions = append(fr.sessions, s)

	for _, method := range navigationEvents {
		events, unwatch := s.Subscribe(method)
		fr.watches, fr.unwatch = append(fr.watches, events), append(fr.unwatch, unwatch)
	}

	attached, unattached := s.Subscribe(target.AttachedToTarget.Method)
	defer unattached()

	if _, err := cdproto.Call(ctx, s, page.Enable, page.EnableParams{}); err != nil {
		return nil, err
	}

	// Chrome attaches the frames that exist already before it answers.
	if _, err := cdproto.Call(ctx, s, target.SetAutoAttach, target.SetAutoAttachParams{AutoAttach: true, Flatten: new(true)}); err != nil {
		return nil, err
	}

	children, err := childSessions(s, attached)
	if err != nil {
		return nil, err
	}

	tree, err := cdproto.Call(ctx, s, page.GetFrameTree, cdproto.Empty{})
	if err != nil {
		return nil, err
	}

	if tree.FrameTree == nil || tree.FrameTree.Frame == nil {
		return nil, fmt.Errorf("%w: Page.getFrameTree has no frame", ErrProtocol)
	}

	if isRoot {
		fr.main = tree.FrameTree.Frame.ID
	}

	fr.collect(s, tree.FrameTree)

	return children, fr.readDocuments(ctx, s, tree.FrameTree.Frame.ID)
}

// childSessions returns the sessions of the frames the auto-attach of s
// reached, from the events that arrived before its answer.
func childSessions(s session, attached <-chan jsontext.Value) ([]session, error) {
	var children []session

	for {
		select {
		case raw, ok := <-attached:
			if !ok {
				return nil, fmt.Errorf("cdp: the frames' sessions were lost: %w", errors.Join(s.conn.failure(), ErrProtocol))
			}

			var ev target.EventAttachedToTarget
			if err := json.Unmarshal(raw, &ev, decodeOptions); err != nil {
				return nil, fmt.Errorf("%w: Target.attachedToTarget: %w", ErrProtocol, err)
			}

			if ev.TargetInfo != nil && ev.TargetInfo.Type == "iframe" {
				children = append(children, session{conn: s.conn, id: ev.SessionID})
			}
		default:
			return children, nil
		}
	}
}

// collect records the loader of every frame of tree that s renders.
func (fr *frames) collect(s session, tree *page.FrameTree) {
	if tree.Frame == nil {
		return
	}

	fr.loaders[tree.Frame.ID] = frameAt{session: s, loader: tree.Frame.LoaderID}

	for _, child := range tree.ChildFrames {
		fr.collect(s, child)
	}
}

// readDocuments reads the documents s renders: the one of its own frame,
// and those of the frames inside it in the same process.
func (fr *frames) readDocuments(ctx context.Context, s session, own cdproto.FrameID) error {
	res, err := cdproto.Call(ctx, s, dom.GetDocument, dom.GetDocumentParams{Depth: new(int64(-1)), Pierce: new(true)})
	if err != nil {
		return err
	}

	if res.Root == nil {
		return fmt.Errorf("%w: DOM.getDocument has no root", ErrProtocol)
	}

	nodes := map[cdproto.NodeID]*cdproto.Node{}
	docs := []*document{{session: s, frame: own, root: res.Root.NodeID}}

	var walk func(n *cdproto.Node)
	walk = func(n *cdproto.Node) {
		nodes[n.NodeID] = n

		if n.FrameID != "" && n.ContentDocument != nil {
			docs = append(docs, &document{session: s, frame: n.FrameID, root: n.ContentDocument.NodeID})
		}

		for _, children := range [][]*cdproto.Node{n.Children, n.ShadowRoots, {n.ContentDocument}, {n.TemplateContent}} {
			for _, c := range children {
				if c != nil {
					walk(c)
				}
			}
		}
	}
	walk(res.Root)

	for _, d := range docs {
		if _, ok := fr.loaders[d.frame]; !ok {
			return fmt.Errorf("%w: frame %s has a document but is not in the frame tree", ErrProtocol, d.frame)
		}

		d.nodes = nodes
	}

	fr.docs = append(fr.docs, docs...)

	return nil
}

// one returns the one element selector names across every document.
func (fr *frames) one(ctx context.Context, selector string) (*element, error) {
	var found []*element

	for _, d := range fr.docs {
		res, err := cdproto.Call(ctx, d.session, dom.QuerySelectorAll, dom.QuerySelectorAllParams{NodeID: d.root, Selector: selector})
		if err != nil {
			return nil, fmt.Errorf("%w: %q: %w", port.ErrFillTarget, selector, err)
		}

		for _, id := range res.NodeIDs {
			found = append(found, &element{doc: d, node: d.nodes[id]})
		}
	}

	if len(found) != 1 || found[0].node == nil {
		return nil, fmt.Errorf("%w: %q names %d elements", port.ErrFillTarget, selector, len(found))
	}

	return found[0], nil
}

// target is what a fill reads of el: its tag, and its type and autocomplete
// attributes as the page wrote them.
func (el *element) target() port.FillTarget {
	t := port.FillTarget{Tag: el.node.NodeName}

	for i := 0; i+1 < len(el.node.Attributes); i += 2 {
		switch strings.ToLower(el.node.Attributes[i]) {
		case "type":
			t.Type = el.node.Attributes[i+1]
		case "autocomplete":
			t.Autocomplete = el.node.Attributes[i+1]
		}
	}

	return t
}

// object returns the element as an object of the adapter's isolated world
// of its document, the world made on first use.
func (el *element) object(ctx context.Context) (runtime.RemoteObjectID, error) {
	d, s := el.doc, el.doc.session

	if d.world == 0 {
		world, err := cdproto.Call(ctx, s, page.CreateIsolatedWorld, page.CreateIsolatedWorldParams{FrameID: d.frame, WorldName: isolatedWorld})
		if err != nil {
			return "", err
		}

		d.world = world.ExecutionContextID
	}

	resolved, err := cdproto.Call(ctx, s, dom.ResolveNode, dom.ResolveNodeParams{BackendNodeID: el.node.BackendNodeID, ExecutionContextID: d.world})

	switch {
	case err != nil:
		return "", err
	case resolved.Object == nil || resolved.Object.ObjectID == "":
		return "", fmt.Errorf("%w: DOM.resolveNode has no object", ErrProtocol)
	default:
		return resolved.Object.ObjectID, nil
	}
}

// call calls fn on the element and returns its result. It never reports
// what the page threw, which could quote what the element holds.
func (el *element) call(ctx context.Context, fn string, args ...*runtime.CallArgument) error {
	_, err := el.callFor(ctx, fn, false, args...)

	return err
}

func (el *element) callFor(ctx context.Context, fn string, byValue bool, args ...*runtime.CallArgument) (*runtime.RemoteObject, error) {
	obj, err := el.object(ctx)
	if err != nil {
		return nil, err
	}

	res, err := cdproto.Call(ctx, el.doc.session, runtime.CallFunctionOn, runtime.CallFunctionOnParams{
		FunctionDeclaration: fn,
		ObjectID:            obj,
		Arguments:           args,
		ReturnByValue:       new(byValue),
	})

	switch {
	case err != nil:
		return nil, err
	case res.ExceptionDetails != nil:
		return nil, errors.New("cdp: the page threw an exception")
	case res.Result == nil:
		return nil, fmt.Errorf("%w: Runtime.callFunctionOn has no result", ErrProtocol)
	default:
		return res.Result, nil
	}
}

// origin returns the origin of the element's own document as the browser
// serializes it: "null" for an opaque one, such as a sandboxed frame's, which
// the frame tree reports as its URL's origin instead.
func (el *element) origin(ctx context.Context) (string, error) {
	res, err := el.callFor(ctx, documentOrigin, true)
	if err != nil {
		return "", err
	}

	var origin string
	if err := json.Unmarshal(res.Value, &origin, decodeOptions); err != nil {
		return "", fmt.Errorf("%w: the origin of a document: %w", ErrProtocol, err)
	}

	return origin, nil
}

// navigated reports whether the tab, or a frame of els, navigated since the
// survey. Each session's frame tree is read again first: the browser sends
// a navigation's event before its answer to a later command, so every
// navigation committed before that answer is in the watch by then. A frame
// whose session went away navigated too.
func (fr *frames) navigated(ctx context.Context, els []*element) bool {
	watched := map[cdproto.FrameID]bool{fr.main: true}
	for _, el := range els {
		watched[el.doc.frame] = true
	}

	for frame := range watched {
		at := fr.loaders[frame]

		tree, err := cdproto.Call(ctx, at.session, page.GetFrameTree, cdproto.Empty{})
		if err != nil || tree.FrameTree == nil || loaderOf(tree.FrameTree, frame) != at.loader {
			return true
		}
	}

	return slices.ContainsFunc(fr.watches, func(w <-chan jsontext.Value) bool { return touched(w, watched) })
}

// touched drains the events w holds and reports whether one names a frame
// of watched, or w ended, which loses what it would have told.
func touched(w <-chan jsontext.Value, watched map[cdproto.FrameID]bool) bool {
	for {
		select {
		case raw, ok := <-w:
			var ev frameEvent
			if !ok || json.Unmarshal(raw, &ev, decodeOptions) != nil || watched[ev.frame()] {
				return true
			}
		default:
			return false
		}
	}
}

// loaderOf returns the loader of frame in tree, empty when tree lacks it.
func loaderOf(tree *page.FrameTree, frame cdproto.FrameID) cdproto.LoaderID {
	if tree.Frame != nil && tree.Frame.ID == frame {
		return tree.Frame.LoaderID
	}

	for _, child := range tree.ChildFrames {
		if loader := loaderOf(child, frame); loader != "" {
			return loader
		}
	}

	return ""
}

// stop ends the navigation watches.
func (fr *frames) stop() {
	for _, unwatch := range fr.unwatch {
		unwatch()
	}
}
