package knowledge

import "context"

// Repeatable returns the docs of an earlier lookup whose calls can be made again:
// those that were read, or dropped for their size. ok is false when a doc is
// missing among them, because a key was removed from its arguments, or because an
// older release read it by its link.
func Repeatable(rows []Row) (docs []Row, ok bool) {
	ok = true
	for _, r := range rows {
		switch {
		case r.Result != ResultRead && r.Result != ResultDropped:
		case r.Redacted || r.Arguments == "":
			ok = false
		default:
			docs = append(docs, r)
		}
	}
	return docs, ok
}

// Repeat makes the calls of docs again (Repeatable), all at the same time, and
// asks no model: each doc keeps its name and its reason. The docs that could be
// read are in the outcome also when others failed or when ctx ended, because a
// model chose them before. A panic gives NoteInternal.
func (l *Lookup) Repeat(ctx context.Context, docs []Row, o Offered) (out Outcome) {
	defer func() {
		if recover() != nil {
			l.logPanic()
			out = Outcome{Note: NoteInternal}
		}
	}()
	c := l.newCalls(o, "")
	defer c.close()
	out = Outcome{Rows: make([]Row, len(docs)), Ended: true}
	byDoc := make([]*newCall, len(docs)) // by doc; nil is one that can't be made
	var todo []newCall
	for i, d := range docs {
		problem := reasonOff
		if tool, ok := o.find(d.SourceID, d.Tool); ok {
			var call newCall
			if call, problem = c.add(tool, d.Arguments); problem == "" {
				todo, byDoc[i] = append(todo, call), &call
				continue
			}
		}
		d.Result, d.Reason, d.Chars, d.ReadAt = ResultFailed, problem, 0, l.now()
		out.Rows[i] = d
	}
	if !c.run(ctx, todo) {
		return Outcome{Note: NoteInternal}
	}
	for i, d := range docs {
		row, call := &out.Rows[i], byDoc[i]
		if call != nil {
			*row = c.rows[call.row]
			row.Name = d.Name
		}
		if row.Result == ResultFailed {
			out.Ended = false
			continue
		}
		row.Result, row.Reason = ResultRead, d.Reason
		out.Docs = append(out.Docs, Doc{Row: *row, Text: c.texts[call.row]})
	}
	switch {
	case out.Ended:
		out.Note = NoteSame
	case len(out.Docs) == 0 && ctx.Err() != nil:
		out.Note = NoteLimit
	}
	return out
}
