# ConnectStar design reference

One direction for the app, the customer portal, the public help center and the wiki: professional
corporate software, calm, dense where an agent works, plain where a customer reads. It reuses the
native opendesk tokens and components; nothing here adds a framework or a second system.

## Direction
- **White-first, layered surfaces.** Grey chrome and sidebar behind white panels (`bg-frame`, `bg-surface`,
  `bg-sunken`), slightly square radii, hairline borders (`border-line`). No decorative gradients or glows.
- **One accent.** Ink (`bg-inverse`) for primary actions; colour is semantic and soft (tinted status, priority,
  SLA pills from `lib/tones.ts`). A workspace may set one brand accent; it colours the brand name only.
- **Type.** Geist and Geist Mono, one scale, sentence case, no em dashes. Headings are not display type.
- **Density.** The agent inbox keeps its three-column layout, shortcuts and filters (owner-approved). The
  portal is a reading surface: `max-w-5xl` frame, `max-w-3xl` for a conversation, lists as ruled rows, not cards.
- **Motion.** Subtle, fast, honours reduced motion (`lib/motion.ts`). No decorative animation in the portal.

## Themes
Light, dark and system are the native `od-theme` preference (`lib/theme.ts`, set before paint by
`boot.js` on the help center and `initTheme` in the app). The portal and the help center share it, so a
customer's choice carries between them. Components use tokens only (`bg-surface`, `text-fg`, `text-fg-3`);
there is no per-theme component. AA contrast is checked in the browser (`CONNECTSTAR-G04/tools/portal_accept.py`).

## Customer portal (one help center)
Header: brand, `Início`, `Base de conhecimento`, `Meus tickets`, primary `Novo ticket`, theme toggle, sign in or out.
Home: search form that goes to the knowledge base, real topics and featured articles from the public help
API (no invented popularity), a "can't find it" block, and the customer's recent tickets once signed in.
List: search, status filters, ID, subject, status, last update. Detail: timeline, files, composer with
attachments. Footer: `Powered by <product>`, language. Private data needs sign-in; the knowledge base follows
its own publication settings; internal notes and the wiki are never reachable.

## Product identity vs workspace vs deployment
- Product name: `PRODUCT_NAME` (default ConnectStar), shown in the header, sign-in, browser title and portal footer.
- Workspace name, logo, accent, help center name and favicon, email sender name: native workspace and brand settings.
- Tefway-specific wording lives in data (workspace name, help center title, categories), never in generic code.
  The Brazilian catalogs that still name "Tefway Atendimento" follow `PRODUCT_NAME` when it changes.

## Checks used
Hallmark's local `sloplint` (app scope), Impeccable's Operate-mode rules (restrained colour, full state set,
skeleton loading, structural responsiveness), and the browser acceptance script. Tools that call the
network or install hooks were not run (see `CONNECTSTAR-G04/01-DESIGN-SYSTEM-AND-UX.md`).
