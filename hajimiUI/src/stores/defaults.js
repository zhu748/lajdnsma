// Factory functions for clean, fresh default state snapshots across Pinia store slices.

export function defaultStatus() {
  return {
    keyCount: 0,
    modelCount: 0,
    retryCount: 0,
    last24hCalls: 0,
    hourlyCalls: 0,
    minuteCalls: 0,
    last24hTokens: 0,
    hourlyTokens: 0,
    minuteTokens: 0,
    enableVertex: false,
    credentialsCount: 0,
    cacheEntries: 0,
  }
}

export function defaultConfig() {
  return {
    maxRequestsPerMinute: 0,
    maxRequestsPerDayPerIp: 0,
    currentTime: '',
    fakeStreaming: false,
    fakeStreamingInterval: 0,
    randomString: false,
    randomStringLength: 0,
    searchMode: false,
    searchPrompt: '',
    enableThinking: true,
    maxThinking: true,
    maxThinkingModelLevels: {},
    concurrentRequests: 0,
    increaseConcurrentOnFailure: 0,
    maxConcurrentRequests: 0,
    maxRetryNum: 0,
    maxEmptyResponses: 0,
    pvpMode: false,
    pvpKey: '',
    pvpMaxRetries: 50,
    responsesDefaultModel: '',
    responsesModelAliases: {},
    claudeDefaultModel: '',
    claudeModelAliases: {},
    enableVertex: false,
    enableVertexExpress: false,
    vertexExpressApiKey: false,
    googleCredentialsJson: false,
    keyRotationStrategy: 'fill',
    debugMode: false,
    debugMaxRecords: 100,
    debugMaxTotalMb: 200,
  }
}

export function defaultDeploy() {
  return {
    repo: '',
    branch: '',
    commit: '',
    commitShort: '',
    commitTime: '',
    source: '',
    githubTokenSet: false,
    githubTokenHint: '',
    githubTokenSource: '',
    upstream: null,
    loading: false,
    error: '',
  }
}

export function defaultDebugCaptureState() {
  return {
    enabled: false,
    count: 0,
    total_bytes: 0,
    max_records: 100,
    max_total_mb: 200,
    records: [],
  }
}

export function defaultMonitor() {
  return { requests: [], counts: {}, tokens: {}, time_series: [] }
}

export function defaultLogRetention() {
  return { capacity: 1000, gap: false, retention_hours: 24 }
}
