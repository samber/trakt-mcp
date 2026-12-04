import {
  FAQ,
  MCP_URL,
  NEVER_STORED,
  NOT_AFFILIATED,
  OPERATOR_NAME,
  READS_PER_MINUTE,
  REPO_URL,
  SECURITY_URL,
  SELF_HOSTING_URL,
  SITE_NAME,
  SITE_SUMMARY,
  SITE_URL,
  STORED,
  TOOLS,
  TOOL_GROUPS,
  TRAKT_CONNECTED_APPS_URL,
  WRITES_PER_MINUTE,
} from './site.ts';

/**
 * Text of /llms.txt (summary) and /llms-full.txt (every fact of the public pages in one file), built from the
 * constants the pages use, so neither can drift from the site or from the tool list the gate compares with
 * internal/tools.
 */

const intro = (): string[] => [
  `# ${SITE_NAME}`,
  '',
  `> ${SITE_SUMMARY} Every call goes to Trakt directly; viewing data is never stored. Open source, written in Go. ${NOT_AFFILIATED}`,
  '',
  `${SITE_NAME} is a hosted remote MCP server for Trakt: paste one URL into Claude or ChatGPT, with no stdio, npx or local install. It is free, MIT licensed, and operated by ${OPERATOR_NAME}.`,
  '',
];

/** Short, quotable facts: what it is, who it is for, price, privacy, limits. */
const keyFacts = (): string[] => [
  '## Key facts',
  '',
  `- What: a hosted remote MCP server for Trakt, with ${TOOLS.length} tools over the Trakt catalog and your own account.`,
  '- For: Trakt users who use Claude or ChatGPT. Nothing to install: paste one connector URL.',
  '- Price: free, with no promise of availability. The server is open source under the MIT license, and you can run your own copy.',
  '- Privacy: your watch history, watchlist, ratings and collection are never stored; every call goes to Trakt directly.',
  `- Limits: ${READS_PER_MINUTE} reading calls and ${WRITES_PER_MINUTE} writing calls per user per minute. Some Trakt features need Trakt VIP, and Trakt's own caps on lists, watchlists and collections apply.`,
  `- Operator: ${OPERATOR_NAME}. ${NOT_AFFILIATED}`,
  '',
];

const connectSection = (): string[] => [
  '## How to connect',
  '',
  `Connector URL to add in an assistant: ${MCP_URL}`,
  '',
  '1. Claude: Settings, Connectors, Add custom connector. ChatGPT: turn on developer mode, then Create app.',
  '2. Paste the connector URL.',
  `3. Sign in with Trakt and approve access to your Trakt account. Access can be revoked at any time in Trakt, under Settings, Connected Apps (${TRAKT_CONNECTED_APPS_URL}).`,
  '',
];

/** Tools by group; the full text also says what each group is for. */
const toolSection = (withGroupDescriptions: boolean): string[] => [
  '## Tools',
  '',
  ...TOOL_GROUPS.flatMap(({ group, title, description }) => [
    `### ${title}`,
    '',
    ...(withGroupDescriptions ? [description, ''] : []),
    ...TOOLS.filter((tool) => tool.group === group).map((tool) => `- \`${tool.name}\`: ${tool.summary}`),
    '',
  ]),
];

const storedSection = (): string[] => [
  '## What the server stores',
  '',
  ...STORED.map((item) => `- ${item}`),
  '',
  '## What the server never stores',
  '',
  ...NEVER_STORED.map((item) => `- ${item}`),
  '',
];

const faqSection = (): string[] => ['## FAQ', '', ...FAQ.flatMap(({ question, answer }) => [`### ${question}`, '', answer, ''])];

const pagesSection = (): string[] => [
  '## Pages',
  '',
  `- [Home](${SITE_URL}/): what the service does and how to connect it.`,
  `- [Privacy policy](${SITE_URL}/privacy): what is stored, what is never stored, and how to erase it.`,
  `- [Terms of service](${SITE_URL}/terms): the conditions for using the hosted service.`,
  `- [Full text for AI assistants](${SITE_URL}/llms-full.txt): every fact above plus the FAQ and what each group of tools is for.`,
  '',
];

const sourceSection = (): string[] => [
  '## Source',
  '',
  `- [Source code and documentation](${REPO_URL}): the Go server and the list of tools.`,
  `- [Self-hosting guide](${SELF_HOSTING_URL}): run your own copy.`,
  `- [Security notes](${SECURITY_URL}): how OAuth, tokens and Trakt credentials are handled.`,
  '',
];

export const llmsText = (): string =>
  [...intro(), ...keyFacts(), ...connectSection(), ...toolSection(false), ...storedSection(), ...pagesSection(), ...sourceSection()].join('\n');

export const llmsFullText = (): string =>
  [
    ...intro(),
    ...keyFacts(),
    ...connectSection(),
    ...toolSection(true),
    ...storedSection(),
    ...faqSection(),
    ...pagesSection(),
    ...sourceSection(),
  ].join('\n');
