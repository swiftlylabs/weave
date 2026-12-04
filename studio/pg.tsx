import { useEffect, useRef, useState, type ReactNode } from "react"
import {
  ArrowDownIcon,
  ArrowUpIcon,
  ChevronDownIcon,
  ChevronLeftIcon,
  ChevronRightIcon,
  DatabaseIcon,
  FilterIcon,
  FolderIcon,
  ListTreeIcon,
  PencilIcon,
  PlayIcon,
  PlusIcon,
  RefreshCwIcon,
  TableIcon,
  TerminalIcon,
  Trash2Icon,
  XIcon,
} from "lucide-react"
import { api, ask, DataTable, done, fail, Field, mount, Null, TreeItem, useSessionState } from "@/lib/studio"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Empty, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { Input } from "@/components/ui/input"
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { Textarea } from "@/components/ui/textarea"

type Column = { name: string; type: string; notNull?: boolean; identity?: boolean; default?: string }
type Named = { name: string; columns: string[] }
type DbTable = {
  schema?: string
  name: string
  columns: Column[]
  primaryKey?: string[]
  primaryKeyName?: string
  uniques?: Named[]
  indexes?: (Named & { unique?: boolean; where?: string })[]
  foreignKeys?: (Named & { refSchema?: string; refTable: string; refColumns: string[]; onDelete?: string; onUpdate?: string })[]
  checks?: { name: string; expr: string }[]
}
type Row = Record<string, unknown>
type Cell = { value: string; isNull: boolean }
type SQLResult = { columns: string[]; rows: (string | null)[][]; truncated: boolean; tag: string }

const limit = 100
const ops = [
  ["=", "="],
  ["<>", "≠"],
  ["<", "<"],
  [">", ">"],
  ["<=", "≤"],
  [">=", "≥"],
  ["like", "LIKE"],
  ["ilike", "ILIKE"],
  ["null", "IS NULL"],
  ["notnull", "IS NOT NULL"],
]
const key = (t: DbTable) => (t.schema ? t.schema + "." : "") + t.name
const ident = (s: string) => (/^[a-z_][a-z0-9_]*$/.test(s) ? s : `"${s.replaceAll('"', '""')}"`)
const qname = (t: DbTable) => (t.schema ? ident(t.schema) + "." : "") + ident(t.name)
const isJSON = (c: Column) => /^jsonb?$/.test(c.type) || c.type.endsWith("[]")
const flat = (v: unknown) => (v === undefined || v === null ? "" : typeof v === "object" ? JSON.stringify(v) : String(v))
const pretty = (v: unknown) => (v === undefined || v === null ? "" : typeof v === "object" ? JSON.stringify(v, null, 2) : String(v))
const parse = (c: Column, s: string) => (isJSON(c) ? JSON.parse(s) : s)

function Studio() {
  // Kept in sessionStorage, so a reload shows the same tables, selection and tab at once. The schema is fetched again below.
  const [tables, setTables] = useSessionState<DbTable[]>("tables", [])
  const [filter, setFilter] = useSessionState("filter", "")
  const [selected, setSelected] = useSessionState<string | undefined>("selected", undefined)
  const [tab, setTab] = useSessionState("tab", "browse")
  const [closedList, setClosedList] = useSessionState<string[]>("closed", [])
  const [loading, setLoading] = useState(false)
  // Read from the fresh schema, so column changes in the open table show up after a refresh.
  const table = tables.find((t) => key(t) === selected)
  const closed = new Set(closedList)

  async function loadSchema() {
    setLoading(true)
    try {
      const s = await api<{ tables: DbTable[] }>("GET", "/api/schema")
      setTables(s.tables)
      // The open table was dropped, so close it.
      if (selected !== undefined && !s.tables.some((x) => key(x) === selected)) setSelected(undefined)
    } catch (e) {
      fail(e)
    } finally {
      setLoading(false)
    }
  }

  useEffect(() => {
    loadSchema()
  }, [])

  // Tables with no schema are in the connection's search path, which is normally public.
  const groups = new Map<string, DbTable[]>()
  for (const t of tables) {
    if (!key(t).toLowerCase().includes(filter.toLowerCase())) continue
    const s = t.schema || "default"
    groups.set(s, [...(groups.get(s) ?? []), t])
  }
  const toggle = (s: string) => setClosedList((c) => (c.includes(s) ? c.filter((x) => x !== s) : [...c, s]))

  return (
    <div className="grid h-screen grid-cols-[16rem_1fr]">
      <aside className="flex min-h-0 flex-col gap-3 border-r bg-card/60 p-3">
        <h1 className="flex items-center gap-2 px-1 font-heading font-medium">
          <DatabaseIcon className="size-4 text-brand" /> weave studio
        </h1>
        <div className="flex gap-2">
          <Input className="min-w-0 flex-1" value={filter} onChange={(e) => setFilter(e.target.value)} placeholder="Filter tables" aria-label="Filter tables" />
          <Button variant="outline" size="icon" aria-label="Refresh tables" title="Refresh tables" disabled={loading} onClick={() => loadSchema()}>
            <RefreshCwIcon className={loading ? "animate-spin" : undefined} />
          </Button>
        </div>
        <nav aria-label="Tables" className="-mx-1 min-h-0 flex-1 overflow-auto">
          {[...groups].map(([s, ts]) => (
            <div key={s}>
              <TreeItem
                depth={0}
                expanded={!closed.has(s)}
                onClick={() => toggle(s)}
                icon={
                  <>
                    {closed.has(s) ? <ChevronRightIcon /> : <ChevronDownIcon />}
                    <FolderIcon />
                  </>
                }
                label={s}
                extra={<span className="text-xs text-muted-foreground tabular-nums">{ts.length}</span>}
              />
              {!closed.has(s) &&
                ts.map((t) => (
                  <TreeItem
                    key={key(t)}
                    depth={1}
                    current={selected === key(t)}
                    onClick={() => {
                      setSelected(key(t))
                      setTab((v) => (v === "structure" ? v : "browse"))
                    }}
                    icon={
                      <>
                        <span className="size-3.5 shrink-0" />
                        <TableIcon />
                      </>
                    }
                    label={t.name}
                    title={key(t)}
                  />
                ))}
            </div>
          ))}
          {tables.length > 0 && groups.size === 0 && <p className="px-2 py-1.5 text-sm text-muted-foreground">No tables match.</p>}
        </nav>
      </aside>
      <main className="flex min-w-0 flex-col">
        <header className="flex items-center gap-3 border-b px-4 py-2">
          <h2 className="mr-auto min-w-0 truncate font-medium">
            {table ? (
              <>
                {table.schema && <span className="text-muted-foreground">{table.schema} / </span>}
                {table.name}
              </>
            ) : (
              <span className="text-muted-foreground">No table selected</span>
            )}
          </h2>
          <Tabs value={tab} onValueChange={(v) => setTab(String(v))}>
            <TabsList>
              <TabsTrigger value="browse" disabled={!table}>
                <TableIcon /> Browse
              </TabsTrigger>
              <TabsTrigger value="structure" disabled={!table}>
                <ListTreeIcon /> Structure
              </TabsTrigger>
              <TabsTrigger value="sql">
                <TerminalIcon /> SQL
              </TabsTrigger>
            </TabsList>
          </Tabs>
        </header>
        {tab !== "sql" &&
          (!table ? (
            <Empty>
              <EmptyHeader>
                <EmptyMedia variant="icon">
                  <DatabaseIcon />
                </EmptyMedia>
                <EmptyTitle>No table open</EmptyTitle>
                <EmptyDescription>Pick a table to browse its rows and structure, or run SQL from the SQL tab.</EmptyDescription>
              </EmptyHeader>
            </Empty>
          ) : tab === "browse" ? (
            <Browse key={key(table)} table={table} />
          ) : (
            <Structure table={table} />
          ))}
        {/* Kept mounted so the statement and its results survive switching tabs. */}
        <Query hidden={tab !== "sql"} table={table} onRan={loadSchema} />
      </main>
    </div>
  )
}

function Browse({ table }: { table: DbTable }) {
  const none = { where: "", op: "=", value: "" }
  const [page, setPage] = useState({ offset: 0, order: "", dir: "asc" })
  const [where, setWhere] = useState(none)
  const [draft, setDraft] = useState({ ...none, where: table.columns[0]?.name ?? "" })
  const [data, setData] = useState<{ rows: Row[]; total: number }>()
  const [tick, setTick] = useState(0)
  const [cell, setCell] = useState<{ row: number; col: string; value: string }>()
  const [dialog, setDialog] = useState<{ row: Row | null }>()
  const cancelled = useRef(false)
  const reload = () => setTick((n) => n + 1)
  const hasPK = !!table.primaryKey?.length
  const path = "/api/rows?table=" + encodeURIComponent(key(table))
  const pk = (r: Row) => Object.fromEntries(table.primaryKey!.map((c) => [c, r[c]]))

  useEffect(() => {
    let stale = false // a slow answer for an older page or filter must not replace the newer one
    const q = new URLSearchParams({ table: key(table), offset: String(page.offset), limit: String(limit), order: page.order, dir: page.dir, ...where })
    api<{ rows: Row[]; total: number }>("GET", "/api/rows?" + q).then((d) => stale || setData(d), fail)
    return () => {
      stale = true
    }
  }, [table, page, where, tick])

  // Enter and clicking away both save through blur; Escape sets cancelled first.
  async function saveCell() {
    const c = cell && data && table.columns.find((x) => x.name === cell.col)
    setCell(undefined)
    if (cancelled.current || !cell || !c || !data) return void (cancelled.current = false)
    const r = data.rows[cell.row]
    if (cell.value === flat(r[c.name])) return
    try {
      await api("PATCH", path, { key: pk(r), values: { [c.name]: parse(c, cell.value) } })
      done(`Saved ${c.name}`)
      reload()
    } catch (e) {
      fail(e)
    }
  }

  async function remove(r: Row) {
    if (!(await ask("Delete this row?", "Delete"))) return
    try {
      await api("DELETE", path, { key: pk(r) })
      done("Row deleted")
      reload()
    } catch (e) {
      fail(e)
    }
  }

  const apply = (w: typeof none) => {
    setPage((p) => ({ ...p, offset: 0 }))
    setWhere(w)
  }
  const noValue = draft.op === "null" || draft.op === "notnull"

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <form
        className="flex flex-wrap items-center gap-2 border-b px-4 py-2"
        onSubmit={(e) => {
          e.preventDefault()
          apply({ ...draft, value: noValue ? "" : draft.value })
        }}
      >
        <FilterIcon className="size-4 text-muted-foreground" />
        <NativeSelect size="sm" aria-label="Filter column" value={draft.where} onChange={(e) => setDraft({ ...draft, where: e.target.value })}>
          {table.columns.map((c) => (
            <NativeSelectOption key={c.name} value={c.name}>
              {c.name}
            </NativeSelectOption>
          ))}
        </NativeSelect>
        <NativeSelect size="sm" aria-label="Operator" value={draft.op} onChange={(e) => setDraft({ ...draft, op: e.target.value })}>
          {ops.map(([v, label]) => (
            <NativeSelectOption key={v} value={v}>
              {label}
            </NativeSelectOption>
          ))}
        </NativeSelect>
        {!noValue && (
          <Input
            className="h-7 w-52"
            aria-label="Filter value"
            placeholder={draft.op.endsWith("like") ? "% matches anything" : "value"}
            value={draft.value}
            onChange={(e) => setDraft({ ...draft, value: e.target.value })}
          />
        )}
        <Button size="sm" variant="outline" type="submit">
          Apply
        </Button>
        {where.where && (
          <Button size="sm" variant="ghost" type="button" onClick={() => apply(none)}>
            <XIcon /> Clear filter
          </Button>
        )}
        <span className="ml-auto text-sm text-muted-foreground tabular-nums">
          {data && (data.total ? `${page.offset + 1}–${page.offset + data.rows.length} of ${data.total}` : "0 rows")}
        </span>
        <Button
          type="button"
          variant="outline"
          size="icon-sm"
          aria-label="Previous page"
          disabled={!data || page.offset === 0}
          onClick={() => setPage((p) => ({ ...p, offset: Math.max(0, p.offset - limit) }))}
        >
          <ChevronLeftIcon />
        </Button>
        <Button
          type="button"
          variant="outline"
          size="icon-sm"
          aria-label="Next page"
          disabled={!data || page.offset + limit >= data.total}
          onClick={() => setPage((p) => ({ ...p, offset: p.offset + limit }))}
        >
          <ChevronRightIcon />
        </Button>
        <Button type="button" variant="outline" size="sm" onClick={reload}>
          <RefreshCwIcon /> Refresh
        </Button>
        <Button type="button" size="sm" onClick={() => setDialog({ row: null })}>
          <PlusIcon /> Insert row
        </Button>
      </form>
      {/* The table's own wrapper must not scroll, or the sticky header would stick to it instead of to this box. */}
      <div className="min-h-0 flex-1 overflow-auto [&>[data-slot=table-container]]:overflow-visible">
        <Table className="w-max min-w-full">
          <TableHeader>
            <TableRow>
              <TableHead className="sticky top-0 z-10 w-0 bg-background" aria-label="Actions" />
              {table.columns.map((c) => (
                <TableHead
                  key={c.name}
                  aria-sort={page.order === c.name ? (page.dir === "asc" ? "ascending" : "descending") : undefined}
                  className="sticky top-0 z-10 h-auto bg-background py-2"
                >
                  <button
                    className="text-left"
                    onClick={() => setPage((p) => ({ ...p, dir: p.order === c.name && p.dir === "asc" ? "desc" : "asc", order: c.name }))}
                  >
                    <span className="flex items-center gap-1">
                      {c.name}
                      {page.order === c.name && (page.dir === "asc" ? <ArrowUpIcon className="size-3.5" /> : <ArrowDownIcon className="size-3.5" />)}
                    </span>
                    <small className="block font-normal text-muted-foreground">
                      {c.type}
                      {table.primaryKey?.includes(c.name) ? " · pk" : ""}
                      {c.notNull ? "" : " · null"}
                    </small>
                  </button>
                </TableHead>
              ))}
            </TableRow>
          </TableHeader>
          <TableBody>
            {data?.rows.map((r, i) => (
              <TableRow key={i}>
                <TableCell className="py-1">
                  <div className="flex gap-0.5">
                    <Button variant="ghost" size="icon-xs" aria-label="Edit row" onClick={() => setDialog({ row: r })}>
                      <PencilIcon />
                    </Button>
                    {hasPK && (
                      <Button variant="ghost" size="icon-xs" aria-label="Delete row" className="hover:text-destructive" onClick={() => remove(r)}>
                        <Trash2Icon />
                      </Button>
                    )}
                  </div>
                </TableCell>
                {table.columns.map((c) =>
                  cell?.row === i && cell.col === c.name ? (
                    <TableCell key={c.name} className="py-1">
                      <Input
                        autoFocus
                        aria-label={c.name}
                        className="h-7 min-w-48 font-mono"
                        value={cell.value}
                        onChange={(e) => setCell({ ...cell, value: e.target.value })}
                        onBlur={saveCell}
                        onKeyDown={(e) => {
                          if (e.key === "Escape") cancelled.current = true
                          if (e.key === "Enter" || e.key === "Escape") e.currentTarget.blur()
                        }}
                      />
                    </TableCell>
                  ) : (
                    <TableCell
                      key={c.name}
                      title={hasPK ? "Double-click to edit" : "Rows of a table without a primary key cannot be edited"}
                      className={"max-w-80 truncate py-2" + (hasPK ? " cursor-text" : "")}
                      onDoubleClick={() => hasPK && setCell({ row: i, col: c.name, value: flat(r[c.name]) })}
                    >
                      {r[c.name] === null ? <Null /> : flat(r[c.name])}
                    </TableCell>
                  )
                )}
              </TableRow>
            ))}
          </TableBody>
        </Table>
        {data?.rows.length === 0 && <p className="p-10 text-sm text-muted-foreground">{where.where ? "No rows match the filter." : "No rows"}</p>}
      </div>
      {dialog && (
        <RowDialog
          table={table}
          row={dialog.row}
          onClose={() => setDialog(undefined)}
          onSaved={() => {
            setDialog(undefined)
            reload()
          }}
        />
      )}
    </div>
  )
}

function RowDialog({ table, row, onClose, onSaved }: { table: DbTable; row: Row | null; onClose: () => void; onSaved: () => void }) {
  const [cells, setCells] = useState<Record<string, Cell>>(() =>
    Object.fromEntries(table.columns.map((c) => [c.name, { value: row ? pretty(row[c.name]) : "", isNull: row ? row[c.name] === null : false }]))
  )
  const hasPK = !!table.primaryKey?.length
  const path = "/api/rows?table=" + encodeURIComponent(key(table))
  const pk = (r: Row) => Object.fromEntries(table.primaryKey!.map((c) => [c, r[c]]))
  const set = (name: string, patch: Partial<Cell>) => setCells((all) => ({ ...all, [name]: { ...all[name], ...patch } }))

  async function save() {
    const values: Row = {}
    try {
      for (const c of table.columns) {
        const f = cells[c.name]
        const wasNull = row ? row[c.name] === null : false
        if (!f.isNull && wasNull && f.value === "") throw new Error(`enter a value for ${c.name}, or keep NULL ticked`)
        if (row && f.value === pretty(row[c.name]) && f.isNull === wasNull) continue
        if (!row && f.value === "" && !f.isNull) continue
        values[c.name] = f.isNull ? null : parse(c, f.value)
      }
      if (row) await api("PATCH", path, { key: pk(row), values })
      else await api("POST", path, { values })
      done(row ? "Row saved" : "Row inserted")
      onSaved()
    } catch (e) {
      fail(e)
    }
  }

  async function remove() {
    if (!row || !(await ask("Delete this row?", "Delete"))) return
    try {
      await api("DELETE", path, { key: pk(row) })
      done("Row deleted")
      onSaved()
    } catch (e) {
      fail(e)
    }
  }

  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-h-[85vh] grid-rows-[auto_minmax(0,1fr)_auto] sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{row ? "Edit row" : "Insert row"}</DialogTitle>
        </DialogHeader>
        <div className="-mx-4 grid gap-3 overflow-auto px-4">
          {table.columns.map((c) => {
            const f = cells[c.name]
            const id = "col-" + c.name
            const Control = isJSON(c) ? Textarea : Input
            return (
              <Field key={c.name} id={id} label={`${c.name} · ${c.type}${c.identity ? " · identity" : ""}${c.default ? " · default " + c.default : ""}`}>
                <Control
                  id={id}
                  className={isJSON(c) ? "min-h-20 font-mono" : undefined}
                  value={f.value}
                  placeholder={!row && (c.identity || c.default) ? "leave empty for the default" : undefined}
                  onChange={(e: { target: { value: string } }) => set(c.name, { value: e.target.value })}
                />
                {!c.notNull && (
                  <label className="flex items-center gap-2 text-xs text-muted-foreground">
                    <Checkbox checked={f.isNull} onCheckedChange={(v) => set(c.name, { isNull: v })} /> NULL
                  </label>
                )}
              </Field>
            )
          })}
        </div>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>
            Cancel
          </Button>
          {row && hasPK && (
            <Button variant="destructive" onClick={remove}>
              Delete
            </Button>
          )}
          <Button disabled={!!row && !hasPK} title={row && !hasPK ? "Rows of a table without a primary key cannot be edited" : undefined} onClick={save}>
            {row ? "Save" : "Insert"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function Section({ title, count, children }: { title: string; count: number; children: ReactNode }) {
  return (
    <section>
      <h3 className="mb-2 text-sm font-medium">
        {title} <span className="font-normal text-muted-foreground tabular-nums">{count}</span>
      </h3>
      {children}
    </section>
  )
}

const cols = (c: string[]) => <code>{c.join(", ")}</code>
const dash = <span className="text-muted-foreground">—</span>

function Structure({ table: t }: { table: DbTable }) {
  const pk = new Set(t.primaryKey)
  const fk = new Set(t.foreignKeys?.flatMap((f) => f.columns))
  return (
    <div className="min-h-0 flex-1 space-y-6 overflow-auto p-4">
      <Section title="Columns" count={t.columns.length}>
        <DataTable
          head={["#", "Name", "Type", "Nullable", "Default", "Keys"]}
          rows={t.columns.map((c, i) => [
            <span className="text-muted-foreground tabular-nums">{i + 1}</span>,
            <span className="font-medium">{c.name}</span>,
            <code>{c.type}</code>,
            c.notNull ? "NO" : "YES",
            c.default ? <code>{c.default}</code> : dash,
            <div className="flex gap-1">
              {pk.has(c.name) && <Badge>PK</Badge>}
              {fk.has(c.name) && <Badge variant="outline">FK</Badge>}
              {c.identity && <Badge variant="secondary">identity</Badge>}
            </div>,
          ])}
        />
      </Section>
      {!!t.primaryKey?.length && (
        <Section title="Primary key" count={1}>
          <DataTable head={["Name", "Columns"]} rows={[[t.primaryKeyName || t.name + "_pkey", cols(t.primaryKey)]]} />
        </Section>
      )}
      {!!t.indexes?.length && (
        <Section title="Indexes" count={t.indexes.length}>
          <DataTable
            head={["Name", "Columns", "Unique", "Where"]}
            rows={t.indexes.map((x) => [x.name, cols(x.columns), x.unique ? "YES" : "NO", x.where ? <code>{x.where}</code> : dash])}
          />
        </Section>
      )}
      {!!t.uniques?.length && (
        <Section title="Unique constraints" count={t.uniques.length}>
          <DataTable head={["Name", "Columns"]} rows={t.uniques.map((x) => [x.name, cols(x.columns)])} />
        </Section>
      )}
      {!!t.foreignKeys?.length && (
        <Section title="Foreign keys" count={t.foreignKeys.length}>
          <DataTable
            head={["Name", "Columns", "References", "On delete", "On update"]}
            rows={t.foreignKeys.map((x) => [
              x.name,
              cols(x.columns),
              <code>
                {(x.refSchema ? x.refSchema + "." : "") + x.refTable}({x.refColumns.join(", ")})
              </code>,
              x.onDelete || "NO ACTION",
              x.onUpdate || "NO ACTION",
            ])}
          />
        </Section>
      )}
      {!!t.checks?.length && (
        <Section title="Checks" count={t.checks.length}>
          <DataTable head={["Name", "Expression"]} rows={t.checks.map((x) => [x.name, <code>{x.expr}</code>])} />
        </Section>
      )}
    </div>
  )
}

function Query({ hidden, table, onRan }: { hidden: boolean; table?: DbTable; onRan: () => void }) {
  const [sql, setSql] = useState("")
  const [res, setRes] = useState<SQLResult>()
  const [error, setError] = useState("")
  const [running, setRunning] = useState(false)

  useEffect(() => {
    if (table) setSql((s) => (s.trim() ? s : `SELECT * FROM ${qname(table)} LIMIT 100;`))
  }, [table])

  async function run() {
    if (!sql.trim() || running) return
    setRunning(true)
    setError("")
    try {
      setRes(await api<SQLResult>("POST", "/api/sql", { sql }))
      onRan() // the statement may have changed the schema
    } catch (e) {
      setRes(undefined)
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setRunning(false)
    }
  }

  return (
    <div hidden={hidden} className="flex min-h-0 flex-1 flex-col">
      <div className="flex flex-col gap-2 border-b p-4">
        <Textarea
          aria-label="SQL"
          spellCheck={false}
          placeholder="SELECT * FROM …"
          className="min-h-36 font-mono"
          value={sql}
          onChange={(e) => setSql(e.target.value)}
          onKeyDown={(e) => {
            if ((e.ctrlKey || e.metaKey) && e.key === "Enter") {
              e.preventDefault()
              run()
            }
          }}
        />
        <div className="flex flex-wrap items-center gap-3">
          <Button size="sm" onClick={run} disabled={running || !sql.trim()}>
            <PlayIcon /> Run
          </Button>
          <span className="text-xs text-muted-foreground">Ctrl+Enter runs. Changes are committed when it finishes.</span>
          {res && (
            <span className="ml-auto text-sm text-muted-foreground tabular-nums">
              {res.tag}
              {res.truncated && ` · first ${res.rows.length} rows shown`}
            </span>
          )}
        </div>
      </div>
      <div className="min-h-0 flex-1 overflow-auto p-4">
        {error && <pre className="rounded-lg border border-destructive/40 bg-destructive/10 p-3 text-sm whitespace-pre-wrap text-destructive">{error}</pre>}
        {res &&
          (res.columns.length ? (
            <DataTable head={res.columns} rows={res.rows.map((r) => r.map((v) => (v === null ? <Null /> : v)))} />
          ) : (
            <p className="text-sm text-muted-foreground">{res.tag || "Done"}.</p>
          ))}
      </div>
    </div>
  )
}

mount(<Studio />)
