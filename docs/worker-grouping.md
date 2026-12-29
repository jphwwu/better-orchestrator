# Grouping workers in the TUI

Press **F2** in the worker list to cycle through conversation, run, state, and flat views. The TUI saves the choice for the next launch. An existing flat-list preference opens in flat mode.

The [compact view](reference.md#compact-view) uses the same grouping and folds as chat.

| View | What the worker list shows |
| --- | --- |
| By conversation | The main screen lists the shared service and private sessions together. Each shared worker belongs to the section of its owner or **No conversation**. Each private session has one section. A private session shown alone or in the Inbox omits the header. |
| By run | One section per exact, case-sensitive run label, across conversations in the current tab. **No run label** comes last. A worker named `Night 06 Profile` appears as `06 Profile` inside the `Night` section. Its full name remains in the history and rename dialog. |
| By state | The three sections are derived from the five worker states (see the glossary). **Needs you** holds `◉` workers (pending approvals and questions) and every worker with an unread reply or unread failure, also while it works on. **Working** holds the other `●` workers, with queued or active work. **Ready, read** holds the remaining workers: `○`, and `✕` once its failure is read. Reading a result updates the list immediately. The detail line identifies the conversation. |
| Flat | Workers appear in snapshot order. Wide terminals use cards and narrow terminals use compact rows. |

Every card starts with the glyph of its worker state: `◉` needs you, `●` working, `✕` failed, `◐` ready with an unread reply, `○` ready and read. In conversation and run views, workers needing attention come first, followed by working workers, then read and ready workers; a section header counts its working workers with `●` and its ready ones with `○`, as their cards show them. Within each set, earlier starts come first. The list keeps the selected worker when it moves. Repository scope applies across all tabs. The main conversation view groups native Claude subagents with the matching owner or private session by ID. Subagents without a matching worker section keep their own heading. [How to tell subagents apart in a narrow list](coordinating-agent.md#name-an-inbox-row)

The source beside a conversation label comes from the caller or session metadata. A worker's runtime, directory and editable title do not identify its coordinator. When a service lacks caller information, the combined view uses the service or client label. Numbers distinguish matching titles and long titles with a common prefix. Selecting a worker activates its service, keeping histories and actions separate even for identical IDs. If that service goes away or is replaced, select a row again before acting.

The combined view uses incremental summaries for inactive sessions. An older service that only returns full histories shows its last snapshot as **cached** until activated. With `tui --session ID`, the list stays on one tab. Tab and Shift+Tab change that tab.

The Inbox table (**Ctrl+L**) shows only the active tab. It uses the view you chose here, with the same section headings, counts and order, and the flat view has no headings. Folds are shared between the main screen and the Inbox, and **Ctrl+G**, a click on a heading and **←** and **→** on a selected heading work on both. With the Inbox filter on (**Ctrl+F**), a section shows only the workers that need reading, its heading counts only those, and a section without any is left out. Claude subagents stand below the workers there too, under a heading for each conversation, with the glyph, name, state and time; finished subagents, and those without an end event for a day, are hidden by the filter.

Press **Ctrl+G** on a worker or click its section heading to fold or unfold it. A folded heading keeps its counts. With a heading selected, worker actions such as cancel are unavailable. Folds belong to the current tab and grouping mode for the lifetime of the TUI. **F3** still opens the next item needing attention and reveals its worker.

Press **F7** on a shared worker owner’s section header in the conversation view to rename that conversation: the dialog has one field, the label, and an empty label is refused. The new label applies to all the conversation's workers and stays until the coordinating agent or you set it again. Press **F7** to rename the selected worker. The name field has focus initially. **Tab** switches between the name and run label, **Ctrl+U** clears the current field, **Enter** saves and **Esc** discards the edits. An empty name restores the repository directory name. An empty run label moves the worker to **No run label**.
