import { createApp } from "vue";
import Workbench from "./Workbench.vue";

export interface Connection { id: string; name: string; db_type: string }
export interface SavedFile { id: string; name: string; folderId?: string | null }
export interface Folder { id: string; name: string }
export interface History { id: string; sql: string; executed_at: string; success: boolean }

export interface WorkspaceReader {
  connections(): Promise<Connection[]>;
  history(): Promise<History[]>;
  library(): Promise<{ files: SavedFile[]; folders: Folder[] }>;
  file(id: string): Promise<{ sql: string } | null>;
}

export interface QuerySource { id: string; name: string }
export interface QueryResult { columns: string[]; rows: (string | null)[][]; truncated: boolean }
export interface QueryRunner {
  sources(): Promise<QuerySource[]>;
  run(connectionId: string, sql: string): Promise<QueryResult>;
}

export function mount(element: HTMLElement, reader: WorkspaceReader, runner: QueryRunner): () => void {
  const app = createApp(Workbench, { reader, runner });
  app.mount(element);
  return () => app.unmount();
}
