export interface UpdateInfo {
  version: string;
  title: string;
  releaseNotes: string;
  downloadUrl: string;
  fileSize: number; // 字节
  publishedAt: string;
  isPrerelease: boolean;
  fileName: string;
}

export type UpdateStatus =
  'idle' | 'checking' | 'no-update' | 'update-available' | 'downloading' | 'downloaded' | 'error';

export interface UpdateProgress {
  globalUpdates?: import('../global-update').GlobalUpdateSnapshot;
  status: UpdateStatus;
  percentage: number;
  message: string;
  error?: string;
}

export interface UpdateCheckResult {
  globalUpdates?: import('../global-update').GlobalUpdateSnapshot;
  hasUpdate: boolean;
  updateInfo?: UpdateInfo;
  error?: string;
}
