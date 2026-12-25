import type { E2EConfig } from 'e2e';
import { web } from '@e2e-dev/web';

export default {
  // 应用共享同一 SQLite 库(唯一事实源),全局配置(设置/密钥)变更需串行,避免跨用例竞争
  workers: 1,
  targets: [{
    engine: web(),
    app: {
      url: process.env.APP_URL ?? 'http://127.0.0.1:8080',
      // 由运行器启动/复用后端:已有进程在跑时直接复用,否则以 ./artifacts/bin/infosentinel serve 启动
      command: {
        executable: './artifacts/bin/infosentinel',
        args: ['serve'],
        inheritEnv: ['INFOSENTINEL_ENCRYPT_KEY'],
        log: '.e2e/logs/app.log',
        reuseExisting: true,
      },
    },
  }],
} satisfies E2EConfig;
