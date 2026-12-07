<script setup lang="ts">
import { onMounted, onUnmounted, ref } from "vue";
import type { QueryRunner, QueryResult, QuerySource } from "./workbench";

const props = defineProps<{ runner: QueryRunner; initialSql?: string }>();
const sources = ref<QuerySource[]>([]);
const source = ref("");
const sql = ref(props.initialSql ?? "");
const result = ref<QueryResult | null>(null);
const message = ref("");
const readingSources = ref(true);
const running = ref(false);
let generation = 0;

async function loadSources() {
  const ticket = ++generation;
  const previous = source.value;
  readingSources.value = true;
  running.value = false;
  result.value = null;
  message.value = "";
  sources.value = [];
  source.value = "";
  try {
    const list = await props.runner.sources();
    if (ticket !== generation) return;
    sources.value = list;
    source.value = list.some(item => item.id === previous) ? previous : props.initialSql === undefined ? list[0]?.id ?? "" : "";
    if (!list.length) {
      sql.value = "";
      message.value = "当前账号没有获授权的 MySQL 数据源。";
    }
  } catch (e) {
    if (ticket === generation) message.value = e instanceof Error ? e.message : "无法读取授权。";
  } finally {
    if (ticket === generation) readingSources.value = false;
  }
}

async function run() {
  if (running.value || readingSources.value || !source.value || !sql.value.trim()) return;
  const ticket = ++generation;
  result.value = null;
  message.value = "";
  running.value = true;
  try {
    const value = await props.runner.run(source.value, sql.value);
    if (ticket === generation) result.value = value;
  } catch (e) {
    if (ticket !== generation) return;
    if (e instanceof Error && e.name === "connection_not_granted") {
      sources.value = sources.value.filter(item => item.id !== source.value);
      source.value = "";
      sql.value = "";
    }
    message.value = e instanceof Error ? e.message : "查询失败。";
  } finally {
    if (ticket === generation) running.value = false;
  }
}

onMounted(loadSources);
onUnmounted(() => { ++generation; });
</script>

<template>
  <section class="team-query" aria-label="MySQL 只读查询">
    <div><small>仅列出明确授权的 MySQL 数据源。单次最多返回 200 行，不支持数据库写入。</small></div>
    <button type="button" :disabled="readingSources || running" @click="loadSources">刷新数据源权限</button>
    <p v-if="readingSources || running || message" role="status">{{ readingSources ? "正在读取授权…" : running ? "正在执行查询…" : message }}</p>
    <form v-if="sources.length" @submit.prevent="run">
      <label>数据源
        <select v-model="source" :disabled="running" required @change="result = null; message = ''">
          <option value="" disabled>请选择数据源</option>
          <option v-for="item in sources" :key="item.id" :value="item.id">{{ item.name }}</option>
        </select>
      </label>
      <label>SQL
        <textarea v-model="sql" :disabled="running" rows="6" maxlength="32768" autocomplete="off" spellcheck="false" required />
      </label>
      <button type="submit" :disabled="running || !source || !sql.trim()">执行只读查询</button>
    </form>
    <section v-if="result" aria-label="查询结果">
      <p role="status">返回 {{ result.rows.length }} 行{{ result.truncated ? "，结果已截断" : "" }}。</p>
      <div class="team-result-scroll" tabindex="0" aria-label="结果表格区域">
        <table>
          <thead><tr><th v-for="(col, index) in result.columns" :key="index" scope="col">{{ col }}</th></tr></thead>
          <tbody><tr v-for="(row, index) in result.rows" :key="index">
            <td v-for="(cell, col) in row" :key="col"><em v-if="cell === null">NULL</em><span v-else>{{ cell }}</span></td>
          </tr></tbody>
        </table>
      </div>
    </section>
  </section>
</template>

<style scoped>
.team-query { display:grid; gap:.6rem; margin-top:.7rem; justify-items:start; }
form, label, .team-query > section { display:grid; gap:.5rem; width:100%; min-width:0; }
select, textarea, button { color:inherit; background:Canvas; border:1px solid #8795a599; border-radius:.4rem; padding:.45rem .65rem; }
textarea { box-sizing:border-box; width:100%; resize:vertical; font-family:monospace; }
button { justify-self:start; cursor:pointer; }
button:disabled { opacity:.6; cursor:default; }
.team-result-scroll { max-width:100%; overflow:auto; }
table { border-collapse:collapse; text-align:start; }
th, td { text-align:start; min-width:4rem; padding:.45rem .7rem; max-width:30rem; overflow-wrap:anywhere; white-space:pre-wrap; border:1px solid #8795a566; }
</style>
