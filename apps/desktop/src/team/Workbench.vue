<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from "vue";
import { Database, FileCode, History as HistoryIcon, RefreshCw } from "@lucide/vue";
import { compareConnectionListNames } from "@/lib/sidebar/connectionNameCompare";
import { splitSearchMatchSegments } from "@/lib/savedSql/savedSqlSearch";
import { databaseIconAssetName } from "@/lib/database/databaseIconAssets";
import mysql from "../../public/icons/database/mysql.svg";
import postgres from "../../public/icons/database/postgres.svg";
import sqlite from "../../public/icons/database/sqlite.svg";
import redis from "../../public/icons/database/redis.svg";
import mongodb from "../../public/icons/database/mongodb.svg";
import QueryWorkspace from "./QueryWorkspace.vue";
import type { Connection, FileEditor, Folder, History, LoadedFile, QueryRunner, SavedFile, WorkspaceReader } from "./workbench";

const props = defineProps<{ reader: WorkspaceReader; runner: QueryRunner; editor?: FileEditor }>();
const logos = new Map(Object.entries({ mysql, postgres, sqlite, redis, mongodb }));
const icon = (kind: string) => logos.get(databaseIconAssetName(kind) ?? "");
const tab = ref<"connections" | "saved" | "history" | "query">("connections");
const connections = ref<Connection[]>([]);
const files = ref<SavedFile[]>([]);
const folders = ref<Folder[]>([]);
const history = ref<History[]>([]);
const filter = ref("");
const selection = ref("");
const sql = ref("");
const queryInput = ref<string>();
const loading = ref(true);
const errors = ref<Partial<Record<"connections" | "saved" | "history", string>>>({});
const opened = ref<LoadedFile | null>(null);
const draft = ref<{name:string; sql:string; source:LoadedFile | null} | null>(null);
const fileStatus = ref("");
const confirmDelete = ref(false);
const fileBusy = ref(false);
const canEdit = computed(() => !!props.editor && !!opened.value?.version && !opened.value.record.isDefaultQuery);

let generation = 0;
let selectionVersion = 0;
const matches = (s: string) => s.toLowerCase().includes(filter.value.trim().toLowerCase());
const sorted = <T extends { name: string }>(rows: T[]) => [...rows].sort((a,b) => compareConnectionListNames(a.name,b.name));
const connectionRows = computed(() => sorted(connections.value).filter(row => matches(row.name + " " + row.db_type)));
const folderName = (id?: string | null) => folders.value.find(folder => folder.id === id)?.name ?? "";
const savedRows = computed(() => sorted(files.value).filter(row => matches(row.name + " " + folderName(row.folderId))));
const historyRows = computed(() => history.value.filter(row => matches(row.sql)));
const pieces = (text: string) => splitSearchMatchSegments(text, filter.value.trim());

function clearFile() {
  ++selectionVersion;
  selection.value = "";
  sql.value = "";
  opened.value = null;
  draft.value = null;
  confirmDelete.value = false;
  fileStatus.value = "";
  fileBusy.value = false;
}
function change(next: typeof tab.value, initialSql?: string) {
  if (next === tab.value && initialSql === undefined) return;
  queryInput.value = next === "query" ? initialSql : undefined;
  tab.value = next;
  filter.value = "";
  clearFile();
}
function openInQuery() {
  const savedSql = opened.value?.record.sql;
  if (savedSql?.trim() && !draft.value && !fileBusy.value && !confirmDelete.value) change("query", savedSql);
}
async function reload() {
  const ticket = ++generation;
  clearFile();
  loading.value = true;
  errors.value = {};
  connections.value = [];
  files.value = [];
  folders.value = [];
  history.value = [];
  async function load<T>(section: "connections" | "saved" | "history", read: () => Promise<T>, apply: (result: T) => void) {
    if (ticket !== generation) return;
    try {
      const result = await read();
      if (ticket === generation) apply(result);
    } catch (e) {
      if (ticket === generation) errors.value[section] = e instanceof Error ? e.message : "无法读取当前栏目，请刷新重试。";
    }
  }
  // Legacy workers serialize requests. One optional section failing must
  // not disable the local library or other sections.
  await load("saved", props.reader.library, library => {
    files.value = library.files;
    folders.value = library.folders;
  });
  await load("connections", props.reader.connections, list => { connections.value = list; });
  await load("history", props.reader.history, entries => { history.value = entries; });
  if (ticket === generation) loading.value = false;
}
async function inspect(row: SavedFile) {
  clearFile();
  const ticket = selectionVersion;
  selection.value = row.id;
  sql.value = "读取中…";
  try {
    const detail = await props.reader.file(row.id);
    if (ticket !== selectionVersion) return;
    opened.value = detail;
    sql.value = detail?.record.sql ?? "这条 SQL 已不存在。";
  } catch (e) {
    if (ticket === selectionVersion) sql.value = e instanceof Error ? e.message : "读取失败。";
  }
}
function newFile() {
  clearFile();
  draft.value = {name:"", sql:"", source:null};
}
function editFile() {
  const current=opened.value;
  if (!current || !canEdit.value) return;
  draft.value={name:current.record.name, sql:current.record.sql, source:current};
  fileStatus.value="";
}
async function storeFile() {
  const input=draft.value;
  if (!input || !props.editor || !input.name.trim() || !input.sql.trim() || fileBusy.value) return;
  const now=new Date().toISOString();
  const basis=input.source?.record ?? {id:crypto.randomUUID(), createdAt:now, connectionId:"", database:""};
  const ticket=selectionVersion;
  fileBusy.value=true;
  fileStatus.value="";
  try {
    await props.editor.save({...basis,name:input.name.trim(),sql:input.sql,updatedAt:now},input.source?.version);
    if (ticket !== selectionVersion) return;
    await reload();
  } catch(e) {
    if (ticket === selectionVersion) fileStatus.value=e instanceof Error ? e.message : "保存失败。";
  } finally {
    if (ticket === selectionVersion) fileBusy.value=false;
  }
}
async function deleteFile() {
  const current=opened.value;
  if (!current || !canEdit.value || !props.editor || fileBusy.value || !confirmDelete.value) return;
  const ticket=selectionVersion;
  fileBusy.value=true;
  fileStatus.value="";
  try {
    await props.editor.remove(current.record.id,current.version);
    if (ticket !== selectionVersion) return;
    await reload();
  } catch(e) {
    if (ticket === selectionVersion) fileStatus.value=e instanceof Error ? e.message : "删除失败。";
  } finally {
    if (ticket === selectionVersion) fileBusy.value=false;
  }
}
onMounted(reload);
onUnmounted(() => { ++generation; ++selectionVersion; });
</script>

<template>
  <section class="team-read" aria-label="DBX 只读工作台">
    <header>
      <div><strong>DBX 工作台</strong> <small>团队预览</small></div>
      <button v-if="tab !== 'query'" type="button" :disabled="loading" @click="reload"><RefreshCw :size="15" aria-hidden="true" /> 刷新</button>
    </header>
    <nav aria-label="工作台栏目">
      <button type="button" :aria-pressed="tab === 'connections'" @click="change('connections')"><Database :size="16" aria-hidden="true" /> 连接</button>
      <button type="button" :aria-pressed="tab === 'saved'" @click="change('saved')"><FileCode :size="16" aria-hidden="true" /> 已保存 SQL</button>
      <button type="button" :aria-pressed="tab === 'history'" @click="change('history')"><HistoryIcon :size="16" aria-hidden="true" /> 查询历史</button>
      <button type="button" :aria-pressed="tab === 'query'" @click="change('query')"><Database :size="16" aria-hidden="true" /> MySQL 查询</button>
    </nav>
    <QueryWorkspace v-if="tab === 'query'" :runner="runner" :initial-sql="queryInput" />
    <template v-else>
    <input v-model="filter" type="search" aria-label="筛选当前栏目" placeholder="筛选当前栏目" autocomplete="off" />
    <p v-if="loading" role="status">正在读取当前账号的工作空间…</p>
    <p v-else-if="errors[tab]" role="status">{{ errors[tab] }}</p>
    <template v-else-if="tab === 'connections'">
      <ul v-if="connectionRows.length">
        <li v-for="row of connectionRows" :key="row.id">
          <img v-if="icon(row.db_type)" :src="icon(row.db_type)" alt="" width="20" height="20" />
          <Database v-else :size="20" aria-hidden="true" />
          <span>{{ row.name }}</span><small>{{ row.db_type }}</small>
        </li>
      </ul>
      <p v-else>没有匹配的连接。</p>
    </template>
    <template v-else-if="tab === 'saved'">
      <button v-if="editor" type="button" data-action="new-file" :disabled="fileBusy" @click="newFile">新建 SQL 文件</button>
      <ul v-if="savedRows.length">
        <li v-for="row of savedRows" :key="row.id">
          <button type="button" :disabled="fileBusy" :aria-pressed="selection === row.id" @click="inspect(row)">
            <FileCode :size="16" aria-hidden="true" />
            <span><template v-for="(piece, i) of pieces(row.name)" :key="i"><mark v-if="piece.matched">{{ piece.text }}</mark><template v-else>{{ piece.text }}</template></template></span>
            <small v-if="folderName(row.folderId)">{{ folderName(row.folderId) }}</small>
          </button>
        </li>
      </ul>
      <p v-else>没有匹配的 SQL。</p>
      <form v-if="draft" class="team-file-edit" @submit.prevent="storeFile">
        <label>文件名 <input v-model="draft.name" name="fileName" :disabled="fileBusy" maxlength="120" required></label>
        <label>SQL <textarea v-model="draft.sql" name="fileSql" :disabled="fileBusy" maxlength="32768" rows="6" required /></label>
        <button type="submit" :disabled="fileBusy">保存文件</button>
        <button type="button" :disabled="fileBusy" @click="draft = null; fileStatus = ''">取消</button>
      </form>
      <template v-else-if="selection">
        <pre aria-label="已保存 SQL 内容">{{ sql }}</pre>
        <button v-if="opened?.record.sql.trim() && !confirmDelete" type="button" data-action="open-in-query" :disabled="fileBusy" @click="openInQuery">在 MySQL 查询中打开</button>
        <template v-if="canEdit">
          <button type="button" data-action="edit-file" :disabled="fileBusy" @click="editFile">编辑</button>
          <button v-if="!confirmDelete" type="button" data-action="delete-file" @click="confirmDelete = true">删除</button>
          <div v-else>
            <p>确认删除当前私有 SQL 文件？</p>
            <button type="button" data-action="confirm-delete" :disabled="fileBusy" @click="deleteFile">确认删除</button>
            <button type="button" :disabled="fileBusy" @click="confirmDelete = false; fileStatus = ''">取消</button>
          </div>
        </template>
      </template>
      <p v-if="fileStatus" role="status">{{ fileStatus }}</p>
    </template>
    <template v-else>
      <p><small>仅显示当前私有 DBX 实例原有的查询历史。不包含团队 MySQL 查询。</small></p>
      <ul v-if="historyRows.length">
        <li v-for="row of historyRows" :key="row.id" class="team-history">
          <div><time>{{ row.executed_at }}</time><small>{{ row.success ? "成功" : "失败" }}</small></div>
          <pre>{{ row.sql }}</pre>
        </li>
      </ul>
      <p v-else>没有匹配的查询历史。</p>
    </template>
    </template>
  </section>
</template>

<style scoped>
.team-read { box-sizing:border-box; max-width:60rem; padding:1rem; margin-block:1rem; border:1px solid #8795a566; border-radius:.65rem; color:CanvasText; background:Canvas; }
header, nav, li, li div { display:flex; align-items:center; gap:.6rem; }
header { justify-content:space-between; }
nav { margin:.75rem 0; flex-wrap:wrap; }
ul { list-style:none; padding:0; }
li { padding:.5rem; border-bottom:1px solid #8795a544; }
li small { margin-inline-start:auto; }
li span, pre { overflow-wrap:anywhere; min-width:0; }
small, time { opacity:.75; }
button, input { color:inherit; background:transparent; border:1px solid #8795a599; padding:.45rem .65rem; border-radius:.4rem; }
button { cursor:pointer; display:inline-flex; align-items:center; gap:.35rem; }
button[aria-pressed="true"] { outline:2px solid #3579d4; }
button:disabled { opacity:.6; cursor:wait; }
input { box-sizing:border-box; width:100%; }
pre { white-space:pre-wrap; margin:.5rem 0; }
.team-history { display:block; }
.team-file-edit, .team-file-edit label { display:grid; gap:.5rem; margin:.5rem 0; }
.team-file-edit button { justify-self:start; }
textarea { color:inherit; background:Canvas; font-family:monospace; }
</style>
