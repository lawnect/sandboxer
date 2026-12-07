export type PageKey = 'overview' | 'hosts' | 'software' | 'network' | 'images' | 'admins' | 'audit';

export type Admin = { id: string; name: string; createdAt: string; lastLoginAt?: string; ssoOnly?: boolean; ssoBound?: boolean };

export type SignInOptions = { password: boolean; sso: boolean };

export type SsoSettings = {
  enabled: boolean;
  label: string;
  issuer: string;
  clientId: string;
  clientSecretSet: boolean;
  clientSecretHint: string;
  clientSecretUnreadable?: boolean;
  scopes: string[];
  groupsClaim: string;
  allowedUsers: string[];
  allowedGroups: string[];
  passwordLogin: boolean;
  redirectUri: string;
  postLogoutRedirectUri: string;
  available: boolean;
  source: 'environment' | 'database' | 'default';
  environment: boolean;
  updatedAt?: string;
};

export type HostKey = { kid: string; algorithm: 'EdDSA' | 'ES256'; thumbprint: string; jwk: string; createdAt: string };

export type Host = { id: string; name: string; origins: string[]; authorizeUrl: string; websocketUrl: string; enabled: boolean; keys: HostKey[]; createdAt: string; updatedAt: string };

export type SoftwareLists = { debian: string[]; pip: string[]; npm: string[]; updatedAt?: string };

export type UpstreamProxy = { url: string; username: string; passwordSet: boolean; passwordUnreadable?: boolean };

export type NetworkSettings = {
  upstreamProxy: UpstreamProxy | null;
  deniedCidrs: string[];
  allowedPorts: number[];
  maxConnectionsPerSession: number;
  maxNewConnectionsPerSecond: number;
  updatedAt?: string;
};

export type SourceStatus = { state: 'none' | 'stale' | 'sample' | 'complete'; verified: number; total: number; upstream: number };

export type ImageInfo = {
  file: string;
  version?: string;
  bytes: number;
  sha256?: string;
  builtAt: string;
  packageCount: number;
  sources?: SourceStatus;
  current: boolean;
  described: boolean;
};

export type BuildState = 'running' | 'succeeded' | 'failed' | 'interrupted';

export type BuildInfo = { id: number; state: BuildState; startedAt: string; finishedAt?: string; startedBy: string; level: number; error?: string };

export type BuildStatus = { enabled: boolean; running: boolean; current: BuildInfo | null; history: BuildInfo[]; log: string[] };

export type ImagesResponse = { images: ImageInfo[]; builder: BuildStatus; softwareUpdatedAt?: string; softwareChangedSinceBuild: boolean };

export type AuditEntry = {
  id: number;
  at: string;
  actor: string;
  actorId?: string;
  action: string;
  target: string;
  detail: Record<string, unknown>;
  ip: string;
  outcome: 'ok' | 'failed';
};

export type AuditPage = { entries: AuditEntry[]; total: number };

export type Overview = {
  builderEnabled: boolean;
  proxySessions: number;
  image: ImageInfo | null;
  imageError?: boolean;
  hosts: { total: number; enabled: number };
  recentChanges: AuditEntry[];
};

export type SessionInfo = { admin: Admin; csrfToken: string };
