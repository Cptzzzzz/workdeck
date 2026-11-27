import { Select } from "../../components/select";
import { lazy, Suspense, useEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import {
  Check,
  ChevronDown,
  ChevronRight,
  File,
  Folder,
  FolderCog,
  RefreshCw,
  Save,
  Download,
  Plus,
  Upload,
  Pencil,
  Trash2,
  Server,
  TerminalSquare,
  X,
  Eye,
  EyeOff,
  PanelsTopLeft,
  Search,
} from "lucide-react";
import type {
  WorkspaceController,
  Document,
  ConflictSnapshot,
} from "./use-workspace";
import type { CreateIntent, DraftIdentity } from "../../services/files/drafts";
import { DirectoryPicker } from "../management/forms";
import type { ComputeNode, TerminalRecord } from "../../types";
import type {
  DeleteStatus,
  DeleteOutcome,
  ArchivedOperation,
} from "../../services/files/types";
import { formatBytes, formatLatency } from "../../network-metrics";
import { FileServiceError } from "../../services/files/client";
const MonacoEditor = lazy(() =>
  import("./monaco-editor").then((m) => ({ default: m.MonacoEditor })),
);
const ConflictDiff = lazy(() =>
  import("./conflict-diff").then((m) => ({ default: m.ConflictDiff })),
);
const HTMLPreview = lazy(() =>
  import("./html-preview").then((m) => ({ default: m.HTMLPreview })),
);
const MarkdownPreview = lazy(() =>
  import("./markdown-preview").then((m) => ({ default: m.MarkdownPreview })),
);
const ImagePreview = lazy(() =>
  import("./image-preview").then((m) => ({ default: m.ImagePreview })),
);
const PDFPreview = lazy(() =>
  import("./pdf-preview").then((m) => ({ default: m.PDFPreview })),
);
const LargeTextPreview = lazy(() =>
  import("./large-text-preview").then((m) => ({ default: m.LargeTextPreview })),
);
const WORKSPACE_FILE_DRAG_TYPE = "application/x-workdeck-workspace-file";

export function WorkspaceSidebar({
  controller,
  onSessions,
  onNodes,
  onNewItem,
  onDelete,
  onChangeRoot,
  onArchivedIntent,
  onArchivedSave,
  onSwitchMode,
  onConfirmRelayDownload,
  node,
  terminal,
}: {
  controller: WorkspaceController;
  onSessions: () => void;
  onNodes: () => void;
  onNewItem: () => void;
  onDelete: (
    path: string,
    directory: boolean,
    intent?: (typeof controller.intents)[number],
  ) => void;
  onChangeRoot: () => void;
  onArchivedIntent: (intent: CreateIntent) => void;
  onArchivedSave: (identity: DraftIdentity, source: "page" | "stored") => void;
  onSwitchMode: () => void;
  onConfirmRelayDownload: (
    size: number,
    signal?: AbortSignal,
  ) => Promise<boolean>;
  node?: ComputeNode;
  terminal?: TerminalRecord;
}) {
  const [filterInput, setFilterInput] = useState("");
  const [renamingPath, setRenamingPath] = useState<string | null>(null);
  const [renameValue, setRenameValue] = useState("");
  const [renameError, setRenameError] = useState("");
  const [renameBusy, setRenameBusy] = useState(false);
  const renameInput = useRef<HTMLInputElement>(null);
  const [contextMenu, setContextMenu] = useState<{
    path: string;
    name: string;
    directory: boolean;
    x: number;
    y: number;
    trigger: HTMLElement;
  } | null>(null);
  const contextRef = useRef<HTMLDivElement>(null);
  const treeRef = useRef<HTMLDivElement>(null);
  const [selectedFiles, setSelectedFiles] = useState<string[]>([]);
  const selectionAnchor = useRef<string | null>(null);
  useEffect(() => {
    setSelectedFiles([]);
    selectionAnchor.current = null;
    setContextMenu(null);
  }, [controller.workspace?.id, controller.workspace?.root_revision]);
  const visibleFiles = () =>
    Array.from(
      treeRef.current?.querySelectorAll<HTMLElement>(
        '[data-tree-file="true"]:not([aria-disabled="true"])',
      ) || [],
      (row) => row.dataset.treePath!,
    );
  const selectFile = (path: string, toggle: boolean, range: boolean) => {
    if (range && selectionAnchor.current) {
      const paths = visibleFiles();
      const from = paths.indexOf(selectionAnchor.current),
        to = paths.indexOf(path);
      if (from >= 0 && to >= 0) {
        const span = paths.slice(Math.min(from, to), Math.max(from, to) + 1);
        setSelectedFiles((previous) =>
          toggle ? [...new Set([...previous, ...span])] : span,
        );
        return;
      }
    }
    selectionAnchor.current = path;
    if (toggle) {
      setSelectedFiles((previous) =>
        previous.includes(path)
          ? previous.filter((p) => p !== path)
          : [...previous, path],
      );
    } else {
      setSelectedFiles([path]);
    }
  };
  const batchMenu =
    !!contextMenu &&
    !contextMenu.directory &&
    selectedFiles.length > 1 &&
    selectedFiles.includes(contextMenu.path);
  useEffect(() => {
    if (renamingPath) {
      renameInput.current?.focus();
      renameInput.current?.select();
    }
  }, [renamingPath]);
  const beginInlineRename = (path: string) => {
    setRenamingPath(path);
    setRenameValue(path.split("/").pop() || path);
    setRenameError("");
    setContextMenu(null);
  };
  const cancelInlineRename = () => {
    setRenamingPath(null);
    setRenameError("");
    setRenameBusy(false);
  };
  const commitInlineRename = async (event: React.FormEvent) => {
    event.preventDefault();
    const path = renamingPath,
      workspace = controller.workspace;
    if (!path || !workspace || renameBusy) return;
    setRenameBusy(true);
    setRenameError("");
    try {
      await controller.renameItem(
        path,
        renameValue,
        workspace.id,
        workspace.root_revision,
      );
      setRenamingPath(null);
    } catch (error) {
      setRenameError((error as Error).message);
    } finally {
      setRenameBusy(false);
    }
  };
  useEffect(() => {
    if (!contextMenu) return;
    contextRef.current
      ?.querySelector<HTMLButtonElement>("button:not(:disabled)")
      ?.focus();
    const dismiss = (event: PointerEvent) => {
      if (!contextRef.current?.contains(event.target as Node))
        setContextMenu(null);
    };
    const key = (event: KeyboardEvent) => {
      if (event.key === "Escape") {
        event.preventDefault();
        contextMenu.trigger.focus();
        setContextMenu(null);
      }
    };
    const close = () => setContextMenu(null);
    window.addEventListener("pointerdown", dismiss);
    window.addEventListener("keydown", key);
    window.addEventListener("resize", close);
    window.addEventListener("scroll", close, true);
    return () => {
      window.removeEventListener("pointerdown", dismiss);
      window.removeEventListener("keydown", key);
      window.removeEventListener("resize", close);
      window.removeEventListener("scroll", close, true);
    };
  }, [contextMenu]);
  const [visibleCounts, setVisibleCounts] = useState<Map<string, number>>(
    new Map(),
  );
  useEffect(() => {
    setFilterInput(
      controller.directoryFilters.get(controller.selectedDirectory) || "",
    );
  }, [controller.selectedDirectory, controller.directoryFilters]);
  const uploadInput = useRef<HTMLInputElement>(null);
  const uploadTarget = useRef<{
    parent: string;
    workspace: string;
    revision: number;
    intent?: (typeof controller.intents)[number];
  } | null>(null);
  const chooseUpload = (intent?: (typeof controller.intents)[number]) => {
    if (!controller.workspace) return;
    uploadTarget.current = {
      parent: controller.selectedDirectory,
      workspace: controller.workspace.id,
      revision: controller.workspace.root_revision,
      intent,
    };
    if (uploadInput.current) {
      uploadInput.current.multiple = !intent;
      uploadInput.current.click();
    }
  };
  const handleTreeKeyDown = (
    event: React.KeyboardEvent<HTMLElement>,
    path: string,
    directory: boolean,
    open: boolean,
    disabled: boolean,
  ) => {
    // Tree items are nested DOM elements; keep a key action scoped to the
    // focused row so ancestor directories do not also toggle or move focus.
    event.stopPropagation();
    const rows = Array.from(
      treeRef.current?.querySelectorAll<HTMLElement>(
        '[role="treeitem"][data-tree-path]:not([aria-disabled="true"])',
      ) || [],
    );
    const index = rows.indexOf(event.currentTarget);
    const focusRow = (row?: HTMLElement) => {
      if (!row) return;
      event.preventDefault();
      row.focus();
    };
    if ((event.ctrlKey || event.metaKey) && event.key.toLowerCase() === "a") {
      event.preventDefault();
      setSelectedFiles(visibleFiles());
      return;
    }
    if (event.key === " " && !directory && !disabled) {
      event.preventDefault();
      selectFile(path, true, event.shiftKey);
      return;
    }
    if (event.key === "ArrowDown") focusRow(rows[index + 1]);
    else if (event.key === "ArrowUp") focusRow(rows[index - 1]);
    else if (event.key === "Home") focusRow(rows[0]);
    else if (event.key === "End") focusRow(rows[rows.length - 1]);
    else if (event.key === "ArrowRight" && directory) {
      event.preventDefault();
      if (!open) void controller.toggle(path);
      else
        focusRow(
          rows.find((row) => row.dataset.treePath?.startsWith(`${path}/`)),
        );
    } else if (event.key === "ArrowLeft" && directory && open) {
      event.preventDefault();
      void controller.toggle(path);
    } else if (event.key === "ArrowLeft") {
      const slash = path.lastIndexOf("/"),
        parent = slash < 0 ? "." : path.slice(0, slash);
      if (parent !== ".")
        focusRow(
          rows.find(
            (row) =>
              row.dataset.treePath === parent &&
              row.getAttribute("aria-expanded") !== null,
          ),
        );
      else {
        event.preventDefault();
        treeRef.current?.parentElement
          ?.querySelector<HTMLButtonElement>(".workbench-root")
          ?.focus();
      }
    } else if ((event.key === "Enter" || event.key === " ") && !disabled) {
      event.preventDefault();
      if (directory) void controller.toggle(path);
      else void controller.openFile(path);
    }
  };
  const selectedTreePath =
    controller.document?.path ||
    controller.preview?.path ||
    (controller.selectedDirectory === "." ? "" : controller.selectedDirectory);
  const firstTreeEntry = controller.directories["."]?.entries[0];
  const firstTreePath = firstTreeEntry
    ? controller.childPath(".", firstTreeEntry.name)
    : "";
  const renderDirectory = (path: string, depth: number): React.ReactNode => {
    const listing = controller.directories[path];
    if (!listing) return null;
    return (
      <>
        {listing.filter && (
          <div
            role="presentation"
            className="file-tree-filter-status"
            style={{ paddingLeft: 12 + depth * 15 }}
          >
            已筛选：{listing.filter}
            {listing.entries.length === 0 && "（无匹配项）"}
          </div>
        )}
        {listing.entries
          .slice(0, visibleCounts.get(path) || 200)
          .map((entry) => {
            const child = controller.childPath(path, entry.name),
              folder = entry.kind === "directory",
              open = controller.expanded.has(child);
            return (
              <div
                key={child}
                className="file-tree-entry"
                role="treeitem"
                aria-expanded={folder ? open : undefined}
                aria-selected={
                  folder
                    ? controller.selectedDirectory === child
                    : selectedFiles.length
                      ? selectedFiles.includes(child)
                      : selectedTreePath === child
                }
                data-tree-file={entry.kind === "file"}
                aria-disabled={entry.restricted || !controller.fileReady}
                aria-label={entry.name}
                data-tree-path={child}
                tabIndex={
                  selectedTreePath === child ||
                  (!selectedTreePath && firstTreePath === child)
                    ? 0
                    : -1
                }
                onContextMenu={(event) => {
                  event.stopPropagation();
                  if (
                    entry.restricted ||
                    !controller.fileReady ||
                    (entry.kind !== "file" && !folder)
                  )
                    return;
                  event.preventDefault();
                  if (folder) setSelectedFiles([]);
                  else if (!selectedFiles.includes(child))
                    selectFile(child, false, false);
                  setContextMenu({
                    path: child,
                    name: entry.name,
                    directory: folder,
                    x: Math.max(
                      4,
                      Math.min(event.clientX, window.innerWidth - 224),
                    ),
                    y: Math.max(
                      4,
                      Math.min(event.clientY, window.innerHeight - 210),
                    ),
                    trigger: event.currentTarget,
                  });
                }}
                onClick={(event) => {
                  // A child file click otherwise bubbles to every open parent
                  // folder, whose click handler collapses that folder.
                  event.stopPropagation();
                  event.currentTarget.focus();
                  if (entry.restricted || !controller.fileReady) return;
                  if (folder) {
                    setSelectedFiles([]);
                    selectionAnchor.current = null;
                  } else if (entry.kind === "file") {
                    selectFile(
                      child,
                      event.ctrlKey || event.metaKey,
                      event.shiftKey,
                    );
                    if (event.ctrlKey || event.metaKey || event.shiftKey)
                      return;
                  }
                  void (folder
                    ? controller.toggle(child)
                    : controller.openFile(child));
                }}
                onKeyDown={(event) =>
                  handleTreeKeyDown(
                    event,
                    child,
                    folder,
                    open,
                    entry.restricted || !controller.fileReady,
                  )
                }
              >
                <div
                  className={
                    "file-tree-row " +
                    (folder && controller.selectedDirectory === child
                      ? "selected-directory"
                      : !folder &&
                          (selectedFiles.length
                            ? selectedFiles.includes(child)
                            : selectedTreePath === child)
                        ? "selected-file"
                        : "")
                  }
                  style={{ paddingLeft: 12 + depth * 15 }}
                  title={entry.restricted ? "此文件类型暂不可操作" : child}
                  draggable={
                    !folder && !entry.restricted && controller.fileReady
                  }
                  onDragStart={(event) => {
                    if (folder || entry.restricted || !controller.fileReady) {
                      event.preventDefault();
                      return;
                    }
                    event.dataTransfer.setData(WORKSPACE_FILE_DRAG_TYPE, child);
                    event.dataTransfer.setData("text/plain", child);
                    event.dataTransfer.effectAllowed = "copy";
                  }}
                >
                  {folder ? (
                    open ? (
                      <ChevronDown size={13} />
                    ) : (
                      <ChevronRight size={13} />
                    )
                  ) : (
                    <span className="file-tree-spacer" />
                  )}
                  {folder ? <Folder size={15} /> : <File size={15} />}
                  {renamingPath === child ? (
                    <form
                      className="file-tree-rename"
                      onSubmit={(event) => void commitInlineRename(event)}
                      onClick={(event) => event.stopPropagation()}
                      onKeyDown={(event) => {
                        event.stopPropagation();
                        if (event.key === "Escape") {
                          event.preventDefault();
                          cancelInlineRename();
                        }
                      }}
                    >
                      <input
                        ref={renameInput}
                        aria-label="重命名文件名称"
                        value={renameValue}
                        maxLength={255}
                        disabled={renameBusy}
                        onChange={(event) => setRenameValue(event.target.value)}
                      />
                      <button
                        type="submit"
                        aria-label="确认重命名"
                        title="保存名称 (Enter)"
                        disabled={renameBusy || !renameValue.trim()}
                      >
                        <Check size={13} />
                      </button>
                      <button
                        type="button"
                        aria-label="取消重命名"
                        title="取消 (Esc)"
                        disabled={renameBusy}
                        onClick={cancelInlineRename}
                      >
                        <X size={13} />
                      </button>
                      {renameError && (
                        <span className="file-tree-rename-error" role="alert">
                          {renameError}
                        </span>
                      )}
                    </form>
                  ) : (
                    <span>{entry.name}</span>
                  )}
                </div>
                {folder && open && (
                  <div role="group">{renderDirectory(child, depth + 1)}</div>
                )}
              </div>
            );
          })}
        {listing.entries.length > (visibleCounts.get(path) || 200) && (
          <button
            className="file-tree-more"
            onClick={() =>
              setVisibleCounts((old) =>
                new Map(old).set(path, (old.get(path) || 200) + 200),
              )
            }
          >
            显示更多（剩余{" "}
            {listing.entries.length - (visibleCounts.get(path) || 200)} 项）
          </button>
        )}
        {listing.truncated && (
          <div role="presentation" className="file-tree-warning">
            目录扫描或结果数量达到上限，列表可能不完整。可选择此目录并按名称筛选。
          </div>
        )}
      </>
    );
  };
  return (
    <div className="workbench-sidebar">
      <div className="workbench-sidebar-title">
        <span>资源管理器</span>
        <div className="workbench-tree-actions">
          <button
            className="icon-button"
            title="更换工作区目录"
            aria-label="更换工作区目录"
            disabled={
              !controller.workspace ||
              !controller.fileReady ||
              controller.renaming
            }
            onClick={onChangeRoot}
          >
            <FolderCog size={16} />
          </button>
          <input
            ref={uploadInput}
            type="file"
            multiple
            hidden
            onChange={(event) => {
              const files = Array.from(event.currentTarget.files || []),
                target = uploadTarget.current;
              event.currentTarget.value = "";
              if (files.length && target)
                void controller
                  .uploadFiles(
                    files,
                    target.parent,
                    target.workspace,
                    target.revision,
                    target.intent,
                  )
                  .catch((e) => {
                    if ((e as Error).name !== "AbortError")
                      controller.reportError((e as Error).message);
                  });
            }}
          />
          <button
            className="icon-button"
            title="上传文件到所选目录"
            aria-label="上传文件到所选目录"
            disabled={
              !controller.supportsCreate ||
              !controller.workspace ||
              !controller.fileReady ||
              !!controller.transfer
            }
            onClick={() => chooseUpload()}
          >
            <Upload size={16} />
          </button>
          <button
            className="icon-button"
            title={
              controller.supportsCreate
                ? "新建文件或文件夹"
                : "请先升级节点以启用文件创建"
            }
            aria-label="新建文件或文件夹"
            disabled={
              !controller.supportsCreate ||
              !controller.workspace ||
              !controller.fileReady
            }
            onClick={onNewItem}
          >
            <Plus size={16} />
          </button>
          <button
            className="icon-button"
            title="刷新文件树"
            aria-label="刷新文件树"
            disabled={!controller.fileReady}
            onClick={() => void controller.refresh()}
          >
            <RefreshCw size={15} />
          </button>
          <button
            className="icon-button"
            type="button"
            title={
              controller.showHidden
                ? "不显示隐藏文件和目录"
                : "显示隐藏文件和目录"
            }
            aria-label="显示隐藏文件和目录"
            aria-pressed={controller.showHidden}
            disabled={!controller.fileReady || controller.renaming}
            onClick={() =>
              void controller.changeShowHidden(!controller.showHidden)
            }
          >
            {controller.showHidden ? <Eye size={16} /> : <EyeOff size={16} />}
          </button>
        </div>
      </div>
      {controller.workspace ? (
        <button
          className={
            "workbench-root " +
            (controller.selectedDirectory === "." ? "selected-directory" : "")
          }
          title={controller.workspace.root_path}
          disabled={!controller.fileReady}
          onClick={() => controller.selectDirectory(".")}
        >
          <Folder size={15} />
          <span>{controller.workspace.root_path}</span>
        </button>
      ) : (
        <div className="workbench-hint">选择一个终端以浏览其工作目录</div>
      )}
      {controller.workspace && (
        <form
          className="file-tree-filter"
          onSubmit={(event) => {
            event.preventDefault();
            setVisibleCounts((old) =>
              new Map(old).set(controller.selectedDirectory, 200),
            );
            void controller.filterDirectory(
              controller.selectedDirectory,
              filterInput,
            );
          }}
        >
          <div>
            <input
              id="directory-filter"
              value={filterInput}
              maxLength={64}
              placeholder={`在 ${controller.selectedDirectory || "."} 中筛选`}
              aria-label={`筛选目录 ${controller.selectedDirectory}`}
              disabled={!controller.fileReady}
              onChange={(event) => setFilterInput(event.target.value)}
            />
            <button
              type="submit"
              aria-label="筛选文件"
              title="筛选文件"
              disabled={!controller.fileReady}
            >
              <Search size={14} />
            </button>
          </div>
          {controller.directoryFilters.get(controller.selectedDirectory) && (
            <button
              type="button"
              onClick={() => {
                setFilterInput("");
                void controller.filterDirectory(
                  controller.selectedDirectory,
                  "",
                );
              }}
            >
              清除筛选
            </button>
          )}
        </form>
      )}
      {controller.workspace && !controller.fileReady && (
        <div className="file-tree-warning" role="status">
          文件连接不可用，以下是上次读取的目录，可能已过期。
        </div>
      )}
      <div
        ref={treeRef}
        className="file-tree"
        role="tree"
        aria-label="工作区文件"
        aria-multiselectable="true"
        aria-description="按 Ctrl 或 Command 加选文件，按 Shift 选择连续文件，右键下载所选文件。"
      >
        {renderDirectory(".", 0)}
      </div>
      {selectedFiles.length > 1 && (
        <div className="file-selection-summary" role="status">
          已选 {selectedFiles.length} 个文件 · 右键下载
        </div>
      )}
      {controller.deletedDrafts.length > 0 && (
        <div className="workbench-intents">
          <b>已删除文件的草稿</b>
          {controller.deletedDrafts.map((d) => (
            <div key={JSON.stringify(d)}>
              <span title={d.path}>{d.path}</span>
              <button
                disabled={!controller.fileReady}
                onClick={() =>
                  void controller
                    .openDeletedDraft(d)
                    .catch((e) => controller.reportError((e as Error).message))
                }
              >
                打开草稿
              </button>
            </div>
          ))}
        </div>
      )}
      {controller.recoverableDrafts.length > 0 && (
        <div className="workbench-intents">
          <b>本地未保存草稿</b>
          {controller.recoverableDrafts.map((d) => (
            <div key={JSON.stringify(d)}>
              <span title={d.path}>{d.path}</span>
              <button
                disabled={!controller.fileReady}
                onClick={() =>
                  void controller
                    .openRecoverableDraft(d)
                    .catch((e) => controller.reportError((e as Error).message))
                }
              >
                打开草稿
              </button>
            </div>
          ))}
        </div>
      )}
      {controller.archivedDrafts.length > 0 && (
        <div className="workbench-intents archived-drafts">
          <b>旧目录的本地草稿</b>
          <small>草稿不会自动写入当前目录；待确认操作可导出完整记录。</small>
          {controller.archivedDrafts.map(
            ({ identity, page, stored, pagePending, storedPending }) => (
              <div key={JSON.stringify(identity)}>
                <span title={identity.path}>
                  修订 {identity.rootRevision} · {identity.path}
                </span>
                <div className="archived-actions">
                  {page && (
                    <button
                      onClick={() =>
                        void downloadArchived(
                          controller,
                          identity,
                          "page",
                          false,
                        ).catch((e) =>
                          controller.reportError((e as Error).message),
                        )
                      }
                    >
                      导出页面文本
                    </button>
                  )}
                  {page && pagePending && (
                    <>
                      <button
                        type="button"
                        onClick={() => onArchivedSave(identity, "page")}
                      >
                        核对页面保存
                      </button>
                      <button
                        onClick={() =>
                          void downloadArchived(
                            controller,
                            identity,
                            "page",
                            true,
                          ).catch((e) =>
                            controller.reportError((e as Error).message),
                          )
                        }
                      >
                        导出页面记录
                      </button>
                    </>
                  )}
                  {stored && (
                    <button
                      onClick={() =>
                        void downloadArchived(
                          controller,
                          identity,
                          "stored",
                          false,
                        ).catch((e) =>
                          controller.reportError((e as Error).message),
                        )
                      }
                    >
                      导出已保存文本
                    </button>
                  )}
                  {stored && storedPending && (
                    <>
                      <button
                        type="button"
                        onClick={() => onArchivedSave(identity, "stored")}
                      >
                        核对已保存记录
                      </button>
                      <button
                        onClick={() =>
                          void downloadArchived(
                            controller,
                            identity,
                            "stored",
                            true,
                          ).catch((e) =>
                            controller.reportError((e as Error).message),
                          )
                        }
                      >
                        导出已保存记录
                      </button>
                    </>
                  )}
                </div>
              </div>
            ),
          )}
        </div>
      )}
      {controller.archivedIntents.length > 0 && (
        <div className="workbench-intents archived-drafts">
          <b>旧目录的待确认操作</b>
          <small>只读取旧记录，不会在当前目录重放操作。</small>
          {controller.archivedIntentsTruncated && (
            <small>
              记录超过 1000 条，当前显示前 1000 条；处理后会继续显示其余记录。
            </small>
          )}
          {controller.archivedIntents.map((intent) => (
            <div key={intent.opID}>
              <span title={intent.path}>
                修订 {intent.rootRevision} · {intent.path}
              </span>
              <div className="archived-actions">
                <button onClick={() => onArchivedIntent(intent)}>
                  核对或导出记录
                </button>
              </div>
            </div>
          ))}
        </div>
      )}
      {controller.transfer && (
        <div className="workbench-hint" role="status">
          {controller.transfer}
          <button onClick={controller.cancelTransfer}>取消传输</button>
        </div>
      )}
      {controller.downloadMessage && (
        <div className="workbench-hint" role="status">
          <span className="file-transfer-result">
            {controller.downloadMessage}
          </span>
          <button onClick={controller.clearDownloadMessage}>关闭</button>
        </div>
      )}
      {controller.intents.length > 0 && (
        <div className="workbench-intents">
          <b>待确认的文件操作</b>
          {controller.intents.map((intent) => (
            <div key={intent.opID}>
              <span title={intent.path}>{intent.path}</span>
              <button
                disabled={
                  !controller.supportsCreate ||
                  !controller.fileReady ||
                  !!controller.transfer ||
                  controller.renaming ||
                  (intent.kind === "rename" && !controller.supportsRename) ||
                  (intent.kind === "delete" && !controller.supportsDelete)
                }
                onClick={() =>
                  intent.kind === "upload"
                    ? chooseUpload(intent)
                    : intent.kind === "delete"
                      ? onDelete(intent.path, !!intent.recursive, intent)
                      : intent.kind === "rename"
                        ? void controller
                            .retryRename(intent)
                            .catch((e) =>
                              controller.reportError((e as Error).message),
                            )
                        : void controller
                            .retryCreate(intent)
                            .catch((e) =>
                              controller.reportError((e as Error).message),
                            )
                }
              >
                {intent.kind === "upload" ? "选择原文件继续" : "核对并继续"}
              </button>
              {intent.kind === "upload" && (
                <>
                  <button
                    disabled={!controller.fileReady || !!controller.transfer}
                    onClick={() =>
                      void controller
                        .checkUploadIntent(intent)
                        .then(controller.reportError)
                        .catch((e) =>
                          controller.reportError((e as Error).message),
                        )
                    }
                  >
                    核对状态
                  </button>
                  <button
                    disabled={!controller.fileReady || !!controller.transfer}
                    onClick={() =>
                      void controller
                        .checkUploadIntent(intent, true)
                        .then(controller.reportError)
                        .catch((e) =>
                          controller.reportError((e as Error).message),
                        )
                    }
                  >
                    取消上传
                  </button>
                </>
              )}
            </div>
          ))}
        </div>
      )}
      <section
        className="workbench-workdeck-panel"
        aria-label="Workdeck 信息与操作"
      >
        <div className="workbench-workdeck-heading">WORKDECK</div>
        <div className="workbench-workdeck-identity">
          <span
            className={
              "workbench-node-indicator " + (node?.online ? "online" : "")
            }
          />
          <span
            className="workbench-workdeck-copy"
            title={node?.name || "未选择节点"}
          >
            <b>{node?.name || "未选择节点"}</b>
            <small title={terminal?.name || "未选择会话"}>
              {terminal?.kind === "codex" ? "Codex · " : "终端 · "}
              {terminal?.name || "未选择会话"}
            </small>
          </span>
        </div>
        <div className="workbench-workdeck-status">
          <details className="file-network">
            <summary title="查看文件传输链路详情">
              <span
                className={
                  "workbench-network-dot " +
                  (controller.fileReady ? "online" : "")
                }
              />
              {controller.fileMetrics?.route === "direct"
                ? "直连"
                : controller.fileMetrics
                  ? "WebSocket 中转"
                  : controller.connection}
              {controller.fileMetrics && (
                <>
                  <span>
                    {formatLatency(
                      controller.fileMetrics.route === "direct"
                        ? controller.fileMetrics.directLatency
                        : controller.fileMetrics.relayLatency,
                    )}
                  </span>
                  <small>
                    ↑
                    {formatBytes(
                      controller.fileMetrics.traffic[
                        controller.fileMetrics.route
                      ].sendRate,
                    )}
                    /s
                  </small>
                  <small>
                    ↓
                    {formatBytes(
                      controller.fileMetrics.traffic[
                        controller.fileMetrics.route
                      ].receiveRate,
                    )}
                    /s
                  </small>
                </>
              )}
            </summary>
            <div className="file-network-details" role="status">
              <div>文件链路：{controller.connection}</div>
              {controller.fileMetrics && (
                <>
                  <div>
                    中转延迟：
                    {formatLatency(controller.fileMetrics.relayLatency)}
                  </div>
                  <div>
                    直连延迟：
                    {formatLatency(controller.fileMetrics.directLatency)}
                  </div>

                  <div>
                    上行：
                    {formatBytes(
                      controller.fileMetrics.traffic[
                        controller.fileMetrics.route
                      ].sendRate,
                    )}
                    /s
                  </div>
                  <div>
                    下行：
                    {formatBytes(
                      controller.fileMetrics.traffic[
                        controller.fileMetrics.route
                      ].receiveRate,
                    )}
                    /s
                  </div>
                  {controller.fileMetrics.adaptiveDelayMs > 0 && (
                    <div>
                      终端优先：文件块间隔{" "}
                      {controller.fileMetrics.adaptiveDelayMs} ms
                    </div>
                  )}
                </>
              )}
            </div>
          </details>
        </div>
        <div className="workbench-management">
          <button title="会话管理" aria-label="会话管理" onClick={onSessions}>
            <TerminalSquare size={17} />
          </button>
          <button title="节点管理" aria-label="节点管理" onClick={onNodes}>
            <Server size={17} />
          </button>
          <button
            title="切换到终端模式"
            aria-label="终端模式"
            onClick={onSwitchMode}
          >
            <PanelsTopLeft size={17} />
          </button>
        </div>
      </section>
      {contextMenu &&
        createPortal(
          <div
            ref={contextRef}
            className="file-context-menu"
            role="menu"
            aria-label={`${contextMenu.name} 的操作`}
            style={{ left: contextMenu.x, top: contextMenu.y }}
          >
            {!batchMenu && !contextMenu.directory && (
              <button
                role="menuitem"
                aria-label={`打开 ${contextMenu.name}`}
                disabled={!controller.fileReady}
                onClick={() => {
                  const path = contextMenu.path;
                  setContextMenu(null);
                  void controller.openFile(path);
                }}
              >
                <File size={14} />
                打开
              </button>
            )}
            {!batchMenu && (
              <button
                role="menuitem"
                aria-label={`重命名 ${contextMenu.name}`}
                disabled={
                  !controller.supportsRename ||
                  controller.renaming ||
                  !controller.fileReady
                }
                onClick={() => {
                  const path = contextMenu.path;
                  setContextMenu(null);
                  beginInlineRename(path);
                }}
              >
                <Pencil size={14} />
                重命名
              </button>
            )}
            {!contextMenu.directory && (
              <button
                role="menuitem"
                aria-label={
                  batchMenu
                    ? `下载所选 ${selectedFiles.length} 个文件（ZIP）`
                    : `下载 ${contextMenu.name}`
                }
                disabled={!!controller.transfer || !controller.fileReady}
                onClick={() => {
                  const path = batchMenu ? selectedFiles : contextMenu.path;
                  setContextMenu(null);
                  void controller
                    .download(path, onConfirmRelayDownload)
                    .catch((e) => {
                      if ((e as Error).name !== "AbortError")
                        controller.reportError((e as Error).message);
                    });
                }}
              >
                <Download size={14} />
                {batchMenu
                  ? `下载所选 ${selectedFiles.length} 个文件（ZIP）`
                  : "下载"}
              </button>
            )}
            {!batchMenu && (
              <>
                <div className="file-context-menu-separator" role="separator" />
                <button
                  role="menuitem"
                  className="danger-text"
                  aria-label={`删除 ${contextMenu.name}`}
                  disabled={
                    !controller.supportsDelete ||
                    controller.renaming ||
                    !controller.fileReady
                  }
                  onClick={() => {
                    const { path, directory } = contextMenu;
                    setContextMenu(null);
                    onDelete(path, directory);
                  }}
                >
                  <Trash2 size={14} />
                  删除
                </button>
              </>
            )}
          </div>,
          document.body,
        )}
    </div>
  );
}

async function downloadArchived(
  controller: WorkspaceController,
  identity: DraftIdentity,
  source: "page" | "stored",
  record: boolean,
) {
  const draft = await controller.exportArchivedDraft(identity, source);
  let blob = new Blob([draft.text], { type: "text/plain;charset=utf-8" }),
    suffix = ".workdeck-draft.txt";
  if (record) {
    const pending = draft.pendingSave;
    if (
      !pending ||
      !(pending.content instanceof Uint8Array) ||
      pending.content.byteLength > 64 * 1024 * 1024
    )
      throw new Error(
        "待确认记录无效或超过 64 MiB，请保留浏览器草稿并先导出文本",
      );
    const { pendingSave: _ignored, ...rest } = draft;
    const prefix = JSON.stringify({
      ...rest,
      format: "workdeck-draft-v1",
    }).slice(0, -1);
    const pendingPrefix = JSON.stringify({
      ...pending,
      content: undefined,
      contentBase64: undefined,
    }).slice(0, -1);
    const parts: BlobPart[] = [
      prefix + ',"pendingSave":' + pendingPrefix + ',"contentBase64":"',
    ];
    for (let offset = 0; offset < pending.content.length; offset += 49152)
      parts.push(
        btoa(
          String.fromCharCode(
            ...pending.content.subarray(offset, offset + 49152),
          ),
        ),
      );
    parts.push('"}}');
    blob = new Blob(parts, { type: "application/json;charset=utf-8" });
    suffix = ".workdeck-draft.json";
  }
  const url = URL.createObjectURL(blob);
  const link = document.createElement("a");
  link.href = url;
  link.download = (identity.path.split("/").pop() || "draft") + suffix;
  link.click();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

function exportDraft(doc: Document) {
  const blob = new Blob([doc.text], { type: "text/plain;charset=utf-8" }),
    url = URL.createObjectURL(blob),
    a = document.createElement("a");
  a.href = url;
  a.download = (doc.path.split("/").pop() || "draft") + ".workdeck-draft.txt";
  a.click();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

export function ArchivedIntentForm({
  controller,
  intent,
  onClose,
  onBusy,
  onRemoved,
}: {
  controller: WorkspaceController;
  intent: CreateIntent;
  onClose: () => void;
  onBusy: (busy: boolean) => void;
  onRemoved: () => void;
}) {
  const [busy, setBusy] = useState(false),
    [checked, setChecked] = useState(false),
    [error, setError] = useState("");
  const [status, setStatus] = useState<ArchivedOperation | null>(null);
  const [outcomes, setOutcomes] = useState<DeleteOutcome[]>([]),
    [offset, setOffset] = useState(0);
  const kinds: Record<CreateIntent["kind"], string> = {
    file: "创建文件",
    directory: "创建文件夹",
    upload: "上传",
    rename: "重命名",
    delete: "删除",
  };
  const states: Record<string, string> = {
    committed: "已完成",
    aborted: "已取消",
    conflict: "发生冲突",
    failed: "失败",
    partial: "部分完成",
    uncertain: "结果不明确",
    prepared: "已准备，结果未确认",
    receiving: "接收中",
    ready: "等待提交",
    committing: "提交中",
    deleting: "删除中",
  };
  const run = async (action: () => Promise<void>) => {
    if (busy) return;
    setBusy(true);
    onBusy(true);
    setError("");
    try {
      await action();
    } catch (e) {
      const err = e as Error & { code?: string };
      setError(
        err.code === "OPERATION_NOT_FOUND"
          ? "节点没有可用的旧操作记录；这不能证明操作没有执行，请检查旧目录并保留记录。"
          : err.message,
      );
    } finally {
      setBusy(false);
      onBusy(false);
    }
  };
  const exportRecord = () => {
    const value = JSON.stringify(
      {
        format: "workdeck-archived-operation-v1",
        intent,
        nodeSnapshot: status,
      },
      null,
      2,
    );
    const url = URL.createObjectURL(
      new Blob([value], { type: "application/json;charset=utf-8" }),
    );
    const a = document.createElement("a");
    a.href = url;
    a.download = `workdeck-operation-${intent.opID}.json`;
    a.click();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  };
  return (
    <div>
      <div className="modal-symbol">
        <FolderCog size={24} />
      </div>
      <h2>核对旧目录操作</h2>
      <p className="modal-description">
        只读取节点日志，不会执行、取消或重试旧操作，也不会修改当前目录。请结合原目录核对实际结果。
      </p>
      <div className="archived-operation-info">
        <div>操作：{kinds[intent.kind] || "未知"}</div>
        <div>旧目录：{intent.rootPath || "未记录，请自行确认原目录"}</div>
        <div>修订：{intent.rootRevision}</div>
        {intent.source && <div>原路径：{intent.source}</div>}
        <div>目标路径：{intent.path}</div>
        <div>操作标识：{intent.opID}</div>
      </div>
      <div className="form-actions archived-operation-actions">
        <button
          type="button"
          className="secondary"
          disabled={
            busy || !controller.fileReady || !controller.supportsArchive
          }
          onClick={() =>
            void run(async () => {
              const result = await controller.inspectArchivedIntent(intent);
              setStatus(result);
              setOutcomes([]);
              setOffset(0);
            })
          }
        >
          核对节点记录
        </button>
        <button
          type="button"
          className="secondary"
          disabled={busy}
          onClick={exportRecord}
        >
          导出本地记录
        </button>
      </div>
      {!controller.supportsArchive && (
        <p className="form-hint">
          节点尚不支持旧记录查询，请升级节点后核对；本地记录仍可导出。
        </p>
      )}
      {status && (
        <div className="workbench-notice" role="status">
          节点记录：{states[status.state] || "未知"}。
          {status.error?.message ? ` ${status.error.message}` : ""}
          {status.delete && (
            <>
              {" "}
              共 {status.delete.count} 项，已删除 {status.delete.deleted ?? 0}{" "}
              项，跳过 {status.delete.skipped ?? 0} 项，未完成{" "}
              {status.delete.pending ?? 0} 项，不确定{" "}
              {status.delete.uncertain ?? 0} 项。
            </>
          )}
          {status.details_expired && <> 删除明细已过期，请检查原目录。</>}
        </div>
      )}
      {status?.delete && !status.details_expired && (
        <div className="archived-outcomes">
          {outcomes.length > 0 && (
            <ul>
              {outcomes.map((item, i) => (
                <li key={`${i}:${item.path}`}>
                  {item.path} · {item.state}
                  {item.error?.message ? ` · ${item.error.message}` : ""}
                </li>
              ))}
            </ul>
          )}
          {offset < status.delete.count && (
            <button
              type="button"
              className="secondary"
              disabled={busy || !controller.fileReady}
              onClick={() =>
                void run(async () => {
                  const page = await controller.archivedDeleteOutcomes(
                    intent,
                    offset,
                  );
                  if (page.next <= offset)
                    throw new Error("节点未返回完整明细，请保留记录");
                  setOutcomes((old) => [...old, ...page.items]);
                  setOffset(page.next);
                })
              }
            >
              {offset ? "继续查看删除明细" : "查看删除明细"}
            </button>
          )}
        </div>
      )}
      {error && (
        <div className="form-error" role="alert">
          {error}
        </div>
      )}
      <label className="checkbox archived-confirm">
        <input
          type="checkbox"
          checked={checked}
          disabled={busy}
          onChange={(event) => setChecked(event.target.checked)}
        />
        我已核对原目录，理解操作可能未完成；仅移除此浏览器的记录。
      </label>
      <div className="form-actions">
        <button
          type="button"
          className="secondary"
          disabled={busy}
          onClick={onClose}
        >
          关闭
        </button>
        <button
          type="button"
          className="primary"
          disabled={busy || !checked}
          onClick={() =>
            void run(async () => {
              await controller.forgetArchivedIntent(intent);
              onRemoved();
            })
          }
        >
          {busy ? "正在处理…" : "确认移除本地记录"}
        </button>
      </div>
    </div>
  );
}

export function ArchivedSaveForm({
  controller,
  identity,
  source,
  onClose,
  onBusy,
}: {
  controller: WorkspaceController;
  identity: DraftIdentity;
  source: "page" | "stored";
  onClose: () => void;
  onBusy: (busy: boolean) => void;
}) {
  const [busy, setBusy] = useState(false),
    [error, setError] = useState(""),
    [status, setStatus] = useState<ArchivedOperation | null>(null);
  const states: Record<string, string> = {
    committed: "已完成",
    aborted: "已取消",
    conflict: "发生冲突",
    failed: "失败",
    uncertain: "结果不明确",
    receiving: "接收中",
    ready: "等待提交",
    committing: "提交中",
  };
  const inspect = async () => {
    if (busy) return;
    setBusy(true);
    onBusy(true);
    setError("");
    try {
      setStatus(await controller.inspectArchivedSave(identity, source));
    } catch (e) {
      const error = e as Error & { code?: string };
      setError(
        error.code === "OPERATION_NOT_FOUND"
          ? "节点没有可用的旧保存记录；这不能证明保存没有执行，请检查旧目录并保留草稿。"
          : error.message,
      );
    } finally {
      setBusy(false);
      onBusy(false);
    }
  };
  return (
    <div>
      <div className="modal-symbol">
        <Save size={24} />
      </div>
      <h2>核对旧目录保存</h2>
      <p className="modal-description">
        读取原保存操作的节点日志，不会重试保存或修改当前目录。即使原快照已提交，之后的草稿修改仍需自行处理。
      </p>
      <div className="archived-operation-info">
        <div>来源：{source === "page" ? "当前页面" : "浏览器已保存草稿"}</div>
        <div>修订：{identity.rootRevision}</div>
        <div>路径：{identity.path}</div>
      </div>
      <div className="form-actions archived-operation-actions">
        <button
          type="button"
          className="secondary"
          disabled={
            busy || !controller.fileReady || !controller.supportsArchive
          }
          onClick={() => void inspect()}
        >
          核对节点记录
        </button>
      </div>
      {!controller.supportsArchive && (
        <p className="form-hint">
          节点尚不支持旧记录查询，请升级节点后核对；草稿及操作记录仍可导出。
        </p>
      )}
      {status && (
        <div className="workbench-notice" role="status">
          节点记录：{states[status.state] || "未知"}。
          {status.error?.message ? ` ${status.error.message}` : ""}
        </div>
      )}
      {error && (
        <div className="form-error" role="alert">
          {error}
        </div>
      )}
      <div className="form-actions">
        <button
          type="button"
          className="secondary"
          disabled={busy}
          onClick={onClose}
        >
          关闭
        </button>
      </div>
    </div>
  );
}

export function WorkspaceRootForm({
  controller,
  terminal,
  node,
  onCancel,
  onBusy,
  onDone,
}: {
  controller: WorkspaceController;
  terminal: TerminalRecord;
  node?: ComputeNode;
  onCancel: () => void;
  onBusy: (busy: boolean) => void;
  onDone: (state: "changed" | "pending") => void;
}) {
  const [original] = useState(() => ({
    workspace: controller.workspace?.id || "",
    revision: controller.workspace?.root_revision || 0,
    terminal: terminal.id,
    root: controller.workspace?.root_path || "",
  }));
  const [path, setPath] = useState(original.root),
    [busy, setBusy] = useState(false),
    [error, setError] = useState("");
  return (
    <form
      onSubmit={async (event) => {
        event.preventDefault();
        if (busy) return;
        setBusy(true);
        onBusy(true);
        setError("");
        try {
          onDone(
            await controller.changeRoot(
              path,
              original.workspace,
              original.revision,
              original.terminal,
            ),
          );
        } catch (e) {
          setError((e as Error).message);
        } finally {
          setBusy(false);
          onBusy(false);
        }
      }}
    >
      <div className="modal-symbol">
        <FolderCog size={24} />
      </div>
      <h2>更换工作区目录</h2>
      <p className="modal-description">
        选择新的文件树根目录。现有终端会继续运行，Shell
        当前目录不会改变。切换前请处理未保存草稿和待确认文件操作。
      </p>
      <fieldset className="directory-fieldset" disabled={busy}>
        <DirectoryPicker
          node={node}
          value={path}
          onChange={setPath}
          purpose="workspace"
          autoFocus
        />
      </fieldset>
      {error && (
        <div className="form-error" role="alert">
          {error}
        </div>
      )}
      <div className="form-actions">
        <button
          type="button"
          className="secondary"
          disabled={busy}
          onClick={onCancel}
        >
          取消
        </button>
        <button
          className="primary"
          disabled={busy || !path || path === original.root}
        >
          {busy ? "正在切换…" : "确认切换目录"}
        </button>
      </div>
    </form>
  );
}
export function WorkspaceEditor({
  controller,
  layoutActions,
  onConfirmRelayDownload,
  onCloseDocument,
  onSaveDeletedAs,
  onDiscardDeleted,
}: {
  controller: WorkspaceController;
  layoutActions: React.ReactNode;
  onConfirmRelayDownload: (
    size: number,
    signal?: AbortSignal,
  ) => Promise<boolean>;
  onCloseDocument: (doc: Document) => void;
  onSaveDeletedAs: (doc: Document) => void;
  onDiscardDeleted: (doc: Document) => void;
}) {
  const doc = controller.document;
  const preview = controller.preview;
  const markdown = !!doc && /\.(?:md|markdown|mdown)$/i.test(doc.path);
  const html = !!doc && /\.html?$/i.test(doc.path);
  const [htmlRevision, refreshHTML] = useState(0);
  const [sourceMode, setSourceMode] = useState<"edit" | "preview" | "split">(
    "edit",
  );
  const [comparison, setComparison] = useState<ConflictSnapshot | null>(null);
  const [comparing, setComparing] = useState(false);
  const [compareError, setCompareError] = useState("");
  const [fileDropActive, setFileDropActive] = useState(false);
  const compareSequence = useRef(0);
  useEffect(() => {
    compareSequence.current++;
    setComparison(null);
    setComparing(false);
    setCompareError("");
    return () => {
      compareSequence.current++;
    };
  }, [doc?.identity.workspaceID, doc?.identity.rootRevision, doc?.path]);
  const compareRemote = async () => {
    if (!doc || comparing) return;
    const sequence = ++compareSequence.current;
    setComparing(true);
    setCompareError("");
    try {
      const snapshot = await controller.readConflict(doc);
      if (sequence === compareSequence.current) setComparison(snapshot);
    } catch (e) {
      if (sequence === compareSequence.current)
        setCompareError((e as Error).message);
    } finally {
      if (sequence === compareSequence.current) setComparing(false);
    }
  };
  useEffect(
    () => setSourceMode("edit"),
    [doc?.identity.workspaceID, doc?.path],
  );
  return (
    <section
      className={
        "workbench-editor" + (fileDropActive ? " file-drop-active" : "")
      }
      aria-label="文件工作区"
      onDragEnterCapture={(event) => {
        if (
          Array.from(event.dataTransfer.types).includes(
            WORKSPACE_FILE_DRAG_TYPE,
          )
        )
          setFileDropActive(true);
      }}
      onDragOverCapture={(event) => {
        if (
          !Array.from(event.dataTransfer.types).includes(
            WORKSPACE_FILE_DRAG_TYPE,
          )
        )
          return;
        event.preventDefault();
        event.dataTransfer.dropEffect = "copy";
        setFileDropActive(true);
      }}
      onDragLeaveCapture={(event) => {
        if (
          event.relatedTarget instanceof Node &&
          event.currentTarget.contains(event.relatedTarget)
        )
          return;
        setFileDropActive(false);
      }}
      onDropCapture={(event) => {
        const path = event.dataTransfer.getData(WORKSPACE_FILE_DRAG_TYPE);
        if (!path) return;
        event.preventDefault();
        event.stopPropagation();
        setFileDropActive(false);
        void controller.openFile(path);
      }}
      onDragEndCapture={() => setFileDropActive(false)}
      onKeyDownCapture={(event) => {
        if (
          doc &&
          (event.ctrlKey || event.metaKey) &&
          event.key.toLowerCase() === "s"
        ) {
          event.preventDefault();
          event.stopPropagation();
          if (
            !doc.saving &&
            !controller.renaming &&
            !doc.warning &&
            !doc.conflict &&
            controller.fileReady
          )
            void controller.save(doc);
        }
      }}
    >
      <div className="workbench-tabs">
        {controller.documents.map(([id, item]) => (
          <div
            key={id}
            className={
              "workbench-tab " + (id === controller.selected ? "active" : "")
            }
          >
            <button
              className="workbench-tab-select"
              onClick={() => controller.select(id)}
              title={item.path}
            >
              <File size={14} />
              <span>{item.path.split("/").pop()}</span>
              {item.text !== item.base && (
                <i className="workbench-unsaved-dot" aria-label="未保存" />
              )}
            </button>
            <button
              className="workbench-tab-close"
              aria-label={`关闭文件 ${item.path}`}
              title="关闭文件"
              onClick={() => onCloseDocument(item)}
            >
              <X size={13} />
            </button>
          </div>
        ))}
        {controller.previews.map(([id, item]) => (
          <div
            key={id}
            className={
              "workbench-tab " + (id === controller.selected ? "active" : "")
            }
          >
            <button
              className="workbench-tab-select"
              onClick={() => controller.select(id)}
              title={item.path}
            >
              <File size={14} />
              <span>{item.path.split("/").pop()}</span>
            </button>
            <button
              className="workbench-tab-close"
              aria-label={`关闭文件 ${item.path}`}
              title="关闭文件"
              onClick={() => controller.closePreview(id)}
            >
              <X size={13} />
            </button>
          </div>
        ))}
        {(markdown || html) && (
          <div
            className="markdown-modes"
            role="group"
            aria-label={html ? "HTML 视图" : "Markdown 视图"}
          >
            <button
              className={sourceMode === "edit" ? "active" : ""}
              aria-pressed={sourceMode === "edit"}
              onClick={() => setSourceMode("edit")}
            >
              编辑
            </button>
            <button
              className={sourceMode === "preview" ? "active" : ""}
              aria-pressed={sourceMode === "preview"}
              onClick={() => setSourceMode("preview")}
            >
              预览
            </button>
            <button
              className={sourceMode === "split" ? "active" : ""}
              aria-pressed={sourceMode === "split"}
              onClick={() => setSourceMode("split")}
            >
              并排
            </button>
            {html && sourceMode !== "edit" && (
              <button
                aria-label="刷新 HTML 预览"
                title="刷新 HTML 预览"
                onClick={() => refreshHTML((v) => v + 1)}
              >
                <RefreshCw size={14} />
              </button>
            )}
          </div>
        )}
        {layoutActions}
      </div>
      <div className="workbench-breadcrumbbar">
        <div className="workbench-breadcrumbs" aria-label="文件路径">
          {controller.workspace && (
            <span title={controller.workspace.root_path}>
              {controller.workspace.root_path
                .split("/")
                .filter(Boolean)
                .slice(-1)[0] || "/"}
            </span>
          )}
          {(doc?.path || preview?.path || "")
            .split("/")
            .filter(Boolean)
            .map((part, index, parts) => (
              <span
                key={`${index}-${part}`}
                className="workbench-breadcrumb-part"
              >
                <ChevronRight size={12} />
                <b className={index === parts.length - 1 ? "current" : ""}>
                  {part}
                </b>
              </span>
            ))}
        </div>
        {doc && (
          <div className="workbench-breadcrumb-actions">
            <span className="workbench-save-state">
              {doc.saving
                ? "正在保存"
                : doc.pending
                  ? "保存待恢复"
                  : doc.text !== doc.base
                    ? "未保存"
                    : "已保存"}
            </span>
            <button
              className="icon-button"
              aria-label="保存文件"
              title="保存 (Ctrl/⌘+S)"
              disabled={
                doc.saving ||
                controller.renaming ||
                !!doc.warning ||
                doc.conflict ||
                !controller.fileReady
              }
              onClick={() => void controller.save(doc)}
            >
              <Save size={15} />
            </button>
          </div>
        )}
      </div>
      {controller.error && (
        <div className="workbench-notice">
          {controller.error}{" "}
          <button onClick={controller.retry}>重新连接</button>
        </div>
      )}
      {controller.unrestoredTabs.length > 0 && (
        <div className="workbench-notice" role="status">
          以下文件标签暂时无法恢复：{controller.unrestoredTabs.join("、")}
          。本地草稿仍会保留。
          <button onClick={controller.retry}>重试恢复</button>
          <button onClick={controller.forgetUnrestoredTabs}>
            移除未恢复的标签
          </button>
        </div>
      )}
      {doc?.conflict && (
        <div className="workbench-notice">
          {doc.deleted
            ? "远端文件已删除，本地草稿已保留。"
            : doc.unavailable
              ? "远端文件不存在或无法访问，本地草稿已保留。"
              : "远端文件已改变，本地草稿已保留。请导出草稿并比较后处理。"}
          {(doc.deleted || doc.unavailable) && (
            <button
              disabled={
                doc.saving ||
                controller.renaming ||
                !controller.fileReady ||
                (!!doc.pending && !doc.pending.spec.create)
              }
              onClick={() => onSaveDeletedAs(doc)}
            >
              {doc.pending ? "核对并继续另存" : "另存为新文件"}
            </button>
          )}
          {!doc.deleted && !doc.unavailable && (
            <button
              disabled={
                doc.saving ||
                !!doc.pending ||
                controller.renaming ||
                !controller.fileReady ||
                comparing
              }
              onClick={() => void compareRemote()}
            >
              {comparing ? "正在读取远端版本…" : "比较远端版本"}
            </button>
          )}
          {(doc.deleted || doc.unavailable) && (
            <button
              disabled={doc.saving || !!doc.pending || controller.renaming}
              onClick={() => onDiscardDeleted(doc)}
            >
              移除本地草稿
            </button>
          )}
          <button onClick={() => exportDraft(doc)}>
            <Download size={14} />
            导出草稿
          </button>
        </div>
      )}
      {doc?.warning && (
        <div className="workbench-notice">
          {doc.warning}{" "}
          <button onClick={() => exportDraft(doc)}>
            <Download size={14} />
            导出内容
          </button>
        </div>
      )}
      {doc?.message && <div className="workbench-notice">{doc.message}</div>}
      {doc?.persistenceError && (
        <div className="workbench-notice">
          草稿未能保存到浏览器：{doc.persistenceError}{" "}
          <button onClick={() => exportDraft(doc)}>
            <Download size={14} />
            导出草稿
          </button>
        </div>
      )}
      {compareError && (
        <div className="workbench-notice" role="alert">
          {compareError}
        </div>
      )}
      {doc && comparison && doc.conflict && (
        <div className="workbench-compare-toolbar">
          <span>左侧：远端版本　右侧：本地草稿</span>
          <button
            disabled={
              doc.saving ||
              !!doc.pending ||
              !!doc.warning ||
              controller.renaming ||
              !controller.fileReady ||
              comparing
            }
            onClick={() => {
              void controller
                .acceptConflictBase(doc, comparison)
                .then(() => setComparison(null))
                .catch((e) => setCompareError((e as Error).message));
            }}
          >
            采用此远端版本作为保存基准
          </button>
          <button
            onClick={() => {
              compareSequence.current++;
              setComparison(null);
              setCompareError("");
            }}
          >
            关闭比较
          </button>
        </div>
      )}
      {doc ? (
        <div className="workbench-document">
          <div
            className={
              "workbench-code " +
              (comparison || ((markdown || html) && sourceMode === "preview")
                ? "hidden"
                : "")
            }
          >
            <Suspense
              fallback={<div className="workbench-empty">正在加载编辑器…</div>}
            >
              <MonacoEditor
                document={doc}
                readOnly={controller.renaming || !!doc.closing}
                onChange={(text) => controller.edit(doc, text)}
                onSave={() => void controller.save(doc)}
              />
            </Suspense>
          </div>
          {comparison && doc.conflict && (
            <div className="workbench-code">
              <Suspense
                fallback={
                  <div className="workbench-empty">正在加载差异视图…</div>
                }
              >
                <ConflictDiff remote={comparison.text} local={doc.text} />
              </Suspense>
            </div>
          )}
          {!comparison && html && sourceMode !== "edit" && (
            <Suspense
              fallback={
                <div className="workbench-empty">正在加载 HTML 预览…</div>
              }
            >
              <HTMLPreview
                key={JSON.stringify(doc.identity)}
                text={doc.text}
                path={doc.path}
                client={controller.client}
                revision={htmlRevision}
              />
            </Suspense>
          )}
          {!comparison &&
            markdown &&
            sourceMode !== "edit" &&
            (controller.client ? (
              <Suspense
                fallback={
                  <div className="workbench-empty">正在加载 Markdown 预览…</div>
                }
              >
                <MarkdownPreview
                  text={doc.text}
                  path={doc.path}
                  client={controller.client}
                  onOpen={(path) => void controller.openFile(path)}
                />
              </Suspense>
            ) : (
              <div className="workbench-empty">文件连接已断开</div>
            ))}
        </div>
      ) : preview && controller.client ? (
        <Suspense
          fallback={<div className="workbench-empty">正在加载预览…</div>}
        >
          {preview.kind === "image" ? (
            <ImagePreview client={controller.client} preview={preview} />
          ) : preview.kind === "pdf" ? (
            <PDFPreview
              key={JSON.stringify(preview.identity)}
              client={controller.client}
              preview={preview}
            />
          ) : (
            <LargeTextPreview
              key={JSON.stringify(preview.identity)}
              client={controller.client}
              preview={preview}
              onDownload={() =>
                void controller
                  .download(preview.path, onConfirmRelayDownload)
                  .catch((e) => {
                    if ((e as Error).name !== "AbortError")
                      controller.reportError((e as Error).message);
                  })
              }
            />
          )}
        </Suspense>
      ) : preview ? (
        <div className="workbench-empty">文件连接已断开</div>
      ) : (
        <div className="workbench-empty">
          从左侧选择文件，或在下方继续使用终端。
        </div>
      )}
    </section>
  );
}

export function CloseDocumentForm({
  controller,
  doc,
  onClose,
}: {
  controller: WorkspaceController;
  doc: Document;
  onClose: () => void;
}) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const act = async (action: "save" | "discard" | "keep") => {
    if (busy) return;
    setBusy(true);
    setError("");
    try {
      await controller.closeDocument(doc, action);
      onClose();
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  };
  const blocked = busy || doc.saving || !!doc.closing;
  return (
    <div>
      <div className="modal-symbol">
        <File size={24} />
      </div>
      <h2>关闭文件</h2>
      <p className="modal-description">
        {doc.path}{" "}
        有未处理的内容。可以保存、放弃修改，或将草稿保留在此浏览器中。
      </p>
      {doc.pending && (
        <div className="form-hint">
          上次保存会在连接恢复后自动继续；放弃修改已禁用，以免覆盖远端结果。
        </div>
      )}
      {doc.conflict && (
        <div className="form-hint">
          文件存在冲突或不可访问；请先比较或另存，才能保存到原路径。
        </div>
      )}
      {error && (
        <div className="form-error" role="alert">
          {error}
        </div>
      )}
      <div className="form-actions close-document-actions">
        <button
          type="button"
          className="secondary"
          disabled={blocked}
          onClick={onClose}
        >
          取消
        </button>
        <button
          type="button"
          className="secondary"
          disabled={blocked || !!doc.pending}
          onClick={() => void act("discard")}
        >
          放弃修改
        </button>
        <button
          type="button"
          className="secondary"
          disabled={blocked}
          onClick={() => void act("keep")}
        >
          保留草稿并关闭
        </button>
        <button
          type="button"
          className="primary"
          disabled={
            blocked ||
            !!doc.pending ||
            doc.conflict ||
            !!doc.deleted ||
            !!doc.unavailable ||
            !!doc.warning ||
            !!doc.persistenceError ||
            !controller.fileReady
          }
          onClick={() => void act("save")}
        >
          保存并关闭
        </button>
      </div>
    </div>
  );
}

export function DiscardDeletedDraftForm({
  controller,
  doc,
  onClose,
}: {
  controller: WorkspaceController;
  doc: Document;
  onClose: () => void;
}) {
  const [busy, setBusy] = useState(false),
    [error, setError] = useState("");
  return (
    <form
      onSubmit={async (e) => {
        e.preventDefault();
        if (busy) return;
        setBusy(true);
        setError("");
        try {
          await controller.discardDeletedDraft(doc);
          onClose();
        } catch (e) {
          setError((e as Error).message);
        } finally {
          setBusy(false);
        }
      }}
    >
      <div className="modal-symbol">
        <Trash2 size={24} />
      </div>
      <h2>移除本地草稿</h2>
      <p className="modal-description">
        将移除此浏览器中 {doc.path} 的草稿，未另存或导出的修改会丢失。
      </p>
      {error && (
        <div className="form-error" role="alert">
          {error}
        </div>
      )}
      <div className="form-actions">
        <button
          type="button"
          className="secondary"
          onClick={onClose}
          disabled={busy}
        >
          取消
        </button>
        <button className="primary" disabled={busy}>
          {busy ? "正在移除…" : "确认移除草稿"}
        </button>
      </div>
    </form>
  );
}

export function SaveDeletedAsForm({
  controller,
  doc,
  onClose,
}: {
  controller: WorkspaceController;
  doc: Document;
  onClose: () => void;
}) {
  const [name, setName] = useState(() => doc.path.split("/").pop() + ".copy");
  const [target] = useState(() => ({
    parent: controller.selectedDirectory,
    id: controller.workspace?.id || "",
    revision: controller.workspace?.root_revision || 0,
  }));
  const [busy, setBusy] = useState(false),
    [error, setError] = useState("");
  return (
    <form
      onSubmit={async (e) => {
        e.preventDefault();
        if (busy) return;
        setBusy(true);
        setError("");
        try {
          await controller.saveDeletedAs(
            doc,
            name,
            target.parent,
            target.id,
            target.revision,
          );
          onClose();
        } catch (e) {
          setError((e as Error).message);
        } finally {
          setBusy(false);
        }
      }}
    >
      <div className="modal-symbol">
        <Save size={24} />
      </div>
      <h2>{doc.unavailable ? "另存不可访问的草稿" : "另存已删除的草稿"}</h2>
      <p className="modal-description">
        {doc.pending
          ? `继续核对并保存到 ${doc.pending.spec.path}`
          : `将在 ${target.parent === "." ? "工作区根目录" : target.parent} 创建新文件，不覆盖已有文件。`}
      </p>
      {!doc.pending && (
        <label>
          新文件名
          <input
            aria-label="另存文件名"
            value={name}
            onChange={(e) => setName(e.target.value)}
            autoFocus
            maxLength={255}
          />
        </label>
      )}
      {error && (
        <div className="form-error" role="alert">
          {error}
        </div>
      )}
      <div className="form-actions">
        <button
          type="button"
          className="secondary"
          disabled={busy}
          onClick={onClose}
        >
          取消
        </button>
        <button className="primary" disabled={busy || (!doc.pending && !name)}>
          {busy ? "正在保存…" : doc.pending ? "核对并继续" : "另存"}
        </button>
      </div>
    </form>
  );
}

export function DeleteItemForm({
  controller,
  path,
  directory,
  existing,
  onClose,
}: {
  controller: WorkspaceController;
  path: string;
  directory: boolean;
  existing?: CreateIntent;
  onClose: () => void;
}) {
  const [target] = useState(() => ({
    id: controller.workspace?.id || "",
    revision: controller.workspace?.root_revision || 0,
  }));
  const [intent, setIntent] = useState<CreateIntent | undefined>(existing),
    [status, setStatus] = useState<DeleteStatus | undefined>();
  const [outcomes, setOutcomes] = useState<DeleteOutcome[]>([]),
    [next, setNext] = useState(0),
    [busy, setBusy] = useState(false),
    [error, setError] = useState("");
  const showPage = async (i: CreateIntent, offset: number) => {
    const page = await controller.deleteOutcomes(i, offset);
    setOutcomes((old) => (offset === 0 ? page.items : [...old, ...page.items]));
    setNext(page.next);
  };
  const inspect = async () => {
    setBusy(true);
    setError("");
    try {
      if (intent) {
        let s = await controller.inspectDelete(intent);
        if (
          ["committed", "partial", "uncertain", "aborted"].includes(s.state)
        ) {
          const result = await controller.executeDelete(intent, false);
          setIntent(result.intent);
          s = result.status;
          await showPage(result.intent, 0);
        }
        setStatus(s);
      } else {
        const r = await controller.beginDelete(
          path,
          directory,
          target.id,
          target.revision,
        );
        setIntent(r.intent);
        setStatus(r.preview);
      }
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  };
  const execute = async (authorize: boolean) => {
    if (!intent) return;
    setBusy(true);
    setError("");
    try {
      const result = await controller.executeDelete(intent, authorize);
      setIntent(result.intent);
      setStatus(result.status);
      if (
        ["committed", "partial", "uncertain", "aborted"].includes(
          result.status.state,
        )
      )
        await showPage(result.intent, 0);
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  };
  const cancel = async () => {
    if (!intent) {
      onClose();
      return;
    }
    setBusy(true);
    setError("");
    try {
      const result = await controller.cancelDelete(intent);
      if (result.state === "aborted") onClose();
      else {
        setStatus(result);
        await showPage(intent, 0);
      }
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  };
  return (
    <div>
      <div className="modal-symbol">
        <Trash2 size={24} />
      </div>
      <h2>删除文件或文件夹</h2>
      <p className="modal-description">
        工作区：{controller.workspace?.root_path || "—"}
        <br />
        路径：{path}
        <br />
        {directory
          ? "将递归处理此目录中确认清单内的所有项目。"
          : "将删除此文件。"}
      </p>
      {!status && (
        <button
          className="secondary"
          disabled={busy}
          onClick={() => void inspect()}
        >
          {busy ? "正在核对…" : intent ? "核对删除状态" : "检查删除范围"}
        </button>
      )}
      {status && (
        <div className="modal-description">
          <p>
            清单：{status.count} 项，其中 {status.directories}{" "}
            个目录；文件总大小 {status.bytes} 字节。
          </p>
          {status.deleted !== undefined && (
            <p>
              已删除 {status.deleted} 项，跳过 {status.skipped} 项，未处理{" "}
              {status.pending} 项，待核对 {status.uncertain} 项。
            </p>
          )}
          {status.state === "prepared" && !intent?.confirmed && (
            <p>确认后开始删除；稍后出现的文件不在本次清单中。</p>
          )}
          {status.state === "uncertain" && (
            <p>结果尚不明确，请检查下方项目和暂存路径；操作记录会保留。</p>
          )}
          {status.state === "partial" && (
            <p>部分项目未删除，请检查下方详情。</p>
          )}
        </div>
      )}
      {outcomes.length > 0 && (
        <div className="delete-outcomes" aria-label="删除结果">
          {outcomes.map((item, index) => (
            <div key={`${index}:${item.path}`}>
              <span>
                {item.path} ·{" "}
                {item.state === "deleted"
                  ? "已删除"
                  : item.state === "skipped"
                    ? "跳过"
                    : item.state === "uncertain"
                      ? "待核对"
                      : "未完成"}
              </span>
              {item.error && <small>{item.error.message}</small>}
            </div>
          ))}
          {status && next < status.count && (
            <button
              className="secondary"
              disabled={busy}
              onClick={() =>
                void showPage(intent!, next).catch((e) =>
                  setError((e as Error).message),
                )
              }
            >
              加载更多结果
            </button>
          )}
        </div>
      )}
      {error && (
        <div className="form-error" role="alert">
          {error}。若结果尚未确认，可在文件树下方核对。
        </div>
      )}
      <div className="form-actions">
        {status && ["committed", "aborted"].includes(status.state) ? (
          <button className="primary" onClick={onClose}>
            完成
          </button>
        ) : (
          <>
            <button
              className="secondary"
              disabled={busy}
              onClick={() =>
                status && ["partial", "uncertain"].includes(status.state)
                  ? onClose()
                  : void cancel()
              }
            >
              {status?.state === "deleting"
                ? "停止剩余项"
                : status && ["partial", "uncertain"].includes(status.state)
                  ? "关闭"
                  : "取消"}
            </button>
            {status?.state === "partial" && (
              <button
                className="primary"
                disabled={busy}
                onClick={() =>
                  void controller
                    .acknowledgeDelete(intent!)
                    .then(onClose)
                    .catch((e) => setError((e as Error).message))
                }
              >
                已查看结果
              </button>
            )}
            {status && ["prepared", "deleting"].includes(status.state) && (
              <button
                className="primary"
                disabled={busy}
                onClick={() => void execute(!intent?.confirmed)}
              >
                {busy
                  ? "正在删除…"
                  : intent?.confirmed
                    ? "继续删除"
                    : "确认删除"}
              </button>
            )}
          </>
        )}
      </div>
    </div>
  );
}

export function CreateItemForm({
  controller,
  onCancel,
  onCreated,
}: {
  controller: WorkspaceController;
  onCancel: () => void;
  onCreated: () => void;
}) {
  const [name, setName] = useState(""),
    [kind, setKind] = useState<"file" | "directory">("file"),
    [target] = useState(() => ({
      parent: controller.selectedDirectory,
      id: controller.workspace?.id || "",
      revision: controller.workspace?.root_revision || 0,
    })),
    [busy, setBusy] = useState(false),
    [error, setError] = useState("");
  return (
    <form
      onSubmit={async (e) => {
        e.preventDefault();
        if (busy) return;
        setBusy(true);
        setError("");
        try {
          await controller.createItem(
            name,
            kind,
            target.parent,
            target.id,
            target.revision,
          );
          onCreated();
        } catch (e) {
          setError((e as Error).message);
        } finally {
          setBusy(false);
        }
      }}
    >
      <div className="modal-symbol">
        <Plus size={24} />
      </div>
      <h2>新建文件或文件夹</h2>
      <p className="modal-description">
        将在工作区目录 {target.parent === "." ? "根目录" : target.parent}{" "}
        中创建。
      </p>
      <label>
        类型
        <Select
          aria-label="创建类型"
          value={kind}
          options={[
            { value: "file", label: "文件" },
            { value: "directory", label: "文件夹" },
          ]}
          onChange={(value) => setKind(value as "file" | "directory")}
        />
      </label>
      <label>
        名称
        <input
          aria-label="文件名称"
          value={name}
          onChange={(e) => setName(e.target.value)}
          autoFocus
          maxLength={255}
        />
      </label>
      {error && (
        <div className="form-error" role="alert">
          {error}。若结果尚未确认，可关闭后在文件树下方核对并继续。
        </div>
      )}
      <div className="form-actions">
        <button
          type="button"
          className="secondary"
          onClick={onCancel}
          disabled={busy}
        >
          取消
        </button>
        <button className="primary" disabled={busy || !name}>
          {busy ? "正在创建…" : "创建"}
        </button>
      </div>
    </form>
  );
}
