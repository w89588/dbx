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

export function mount(element: HTMLElement, reader: WorkspaceReader): () => void {
  const app = createApp(Workbench, { reader });
  app.mount(element);
  return () => app.unmount();
}
