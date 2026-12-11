import { reactive } from 'vue'
import type { Me, Meta } from './types'

// 不用 pinia：登录后身份和站点元信息放一个 reactive 里即可。
// 状态不落 localStorage，每次进入应用都由 /api/me 重新拉取。
export const store = reactive({
  me: null as Me | null,
  meta: null as Meta | null,
  loaded: false,
  // boot 期间 /api/me 的 promise：路由角色分流在首帧等待它，避免管理员落地错位
  ready: null as Promise<void> | null
})

// 开源仓库地址（页脚版权行出口）
export const REPO_URL = 'https://github.com/leehom0123/openvpn-portal'
