<compaction_request>
Your context is being compacted now. Don't call any tools: reply only with a summary of the conversation above. It replaces everything above except the most recent messages, which stay verbatim after it; don't assume any particular message of the user's survives, so cover his requests and decisions from the whole conversation, recent ones included.

Keep it short, about 2,000 to 5,000 tokens. You will re-read your durable state after the compaction: `lead_list` (every open lead, its command and state, and its open or proposed questions), the topic entry files, and any daily plan or handoff file your instructions name. So point to those rather than restating them, and spend the words on what exists nowhere else:

## Thread
What the user and you were in the middle of discussing, in a few sentences: his latest request, where it stands, and what you owe him next.

## Unrecorded decisions and instructions
Decisions he made and instructions he gave in this conversation that no topic file or lead holds yet, each in his exact words, with the topic it belongs to. Leave this out when everything is recorded.

## Waiting on the user
Your open asks are in `lead_list`, so don't list them. Note only what you put to him in prose that no ask or proposal holds.

## Leads and questions
One line per open lead or pending question you were tracking: its handle or question id and anything about it that `lead_list` can't show, such as what you told the lead or what you promised the user about it. No restated briefs or reports.

## Re-onboard
The files and leads to read first to pick the thread back up, as paths and handles; for a discussion still going, the doc sections its decisions went to.

Leave out handled wake notices, closed leads, lead reports already recorded in topic files, and your own reads, which you can redo.
</compaction_request>
