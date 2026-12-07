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
import type { Connection, Folder, History, QueryRunner, SavedFile, WorkspaceReader } from "./workbench";

const props = defineProps<{ reader: WorkspaceReader; runner: QueryRunner }>();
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
const loading = ref(true);
const error = ref("");
let generation = 0;
let selectionVersion = 0;
const matches = (s: string) => s.toLowerCase().includes(filter.value.trim().toLowerCase());
const sorted = <T extends { name: string }>(rows: T[]) => [...rows].sort((a,b) => compareConnectionListNames(a.name,b.name));
const connectionRows = computed(() => sorted(connections.value).filter(row => matches(row.name + " " + row.db_type)));
const folderName = (id?: string | null) => folders.value.find(folder => folder.id === id)?.name ?? "";
const savedRows = computed(() => sorted(files.value).filter(row => matches(row.name + " " + folderName(row.folderId))));
const historyRows = computed(() => history.value.filter(row => matches(row.sql)));
const pieces = (text: string) => splitSearchMatchSegments(text, filter.value.trim());

function change(next: typeof tab.value) {
  tab.value = next;
  filter.value = "";
  ++selectionVersion;
  selection.value = "";
  sql.value = "";
}
async function reload() {
  const ticket = ++generation;
  ++selectionVersion;
  loading.value = true;
  error.value = "";
  selection.value = "";
  sql.value = "";
  connections.value = [];
  files.value = [];
  folders.value = [];
  history.value = [];
  try {
    // The private DBX worker serves one request at a time.
    const list = await props.reader.connections();
    if (ticket !== generation) return;
    const library = await props.reader.library();
    if (ticket !== generation) return;
    const entries = await props.reader.history();
    if (ticket !== generation) return;
    connections.value = list;
    files.value = library.files;
    folders.value = library.folders;
    history.value = entries;
  } catch (e) {
    if (ticket === generation) error.value = e instanceof Error ? e.message : "工作空间尚未加载。";
  } finally {
    if (ticket === generation) loading.value = false;
  }
}
async function inspect(row: SavedFile) {
  const ticket = ++selectionVersion;
  selection.value = row.id;
  sql.value = "读取中…";
  try {
    const detail = await props.reader.file(row.id);
    if (ticket === selectionVersion) sql.value = detail?.sql ?? "这条 SQL 已不存在。";
  } catch (e) {
    if (ticket === selectionVersion) sql.value = e instanceof Error ? e.message : "读取失败。";
  }
}
onMounted(reload);
onUnmounted(() => { ++generation; ++selectionVersion; });
</script>

<template>
  <section class="team-read" aria-label="DBX 只读工作台">
    <header>
      <div><strong>DBX 工作台</strong> <small>只读预览</small></div>
      <button v-if="tab !== 'query'" type="button" :disabled="loading" @click="reload"><RefreshCw :size="15" aria-hidden="true" /> 刷新</button>
    </header>
    <nav aria-label="工作台栏目">
      <button type="button" :aria-pressed="tab === 'connections'" @click="change('connections')"><Database :size="16" aria-hidden="true" /> 连接</button>
      <button type="button" :aria-pressed="tab === 'saved'" @click="change('saved')"><FileCode :size="16" aria-hidden="true" /> 已保存 SQL</button>
      <button type="button" :aria-pressed="tab === 'history'" @click="change('history')"><HistoryIcon :size="16" aria-hidden="true" /> 查询历史</button>
      <button type="button" :aria-pressed="tab === 'query'" @click="change('query')"><Database :size="16" aria-hidden="true" /> MySQL 查询</button>
    </nav>
    <QueryWorkspace v-if="tab === 'query'" :runner="runner" />
    <template v-else>
    <input v-model="filter" type="search" aria-label="筛选当前栏目" placeholder="筛选当前栏目" autocomplete="off" />
    <p v-if="loading" role="status">正在读取当前账号的工作空间…</p>
    <p v-else-if="error" role="status">{{ error }}</p>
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
      <ul v-if="savedRows.length">
        <li v-for="row of savedRows" :key="row.id">
          <button type="button" :aria-pressed="selection === row.id" @click="inspect(row)">
            <FileCode :size="16" aria-hidden="true" />
            <span><template v-for="(piece, i) of pieces(row.name)" :key="i"><mark v-if="piece.matched">{{ piece.text }}</mark><template v-else>{{ piece.text }}</template></template></span>
            <small v-if="folderName(row.folderId)">{{ folderName(row.folderId) }}</small>
          </button>
        </li>
      </ul>
      <p v-else>没有匹配的 SQL。</p>
      <pre v-if="selection" aria-label="已保存 SQL 内容">{{ sql }}</pre>
    </template>
    <template v-else>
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
</style>
