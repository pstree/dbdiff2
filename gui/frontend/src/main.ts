import { createApp } from 'vue'
import App from './App.vue'
import './style.css'

declare global {
  interface Window {
    // 由 @wailsio/runtime 注入，webview 里由 wails 调用它派发事件
    _wails?: {
      dispatchWailsEvent?: (event: { name: string; data: unknown }) => void
    }
  }
}

// 与 web.go 里的 webPort 保持一致
const webPort = '18066'

// 浏览器访问时（端口 18066）后端的事件通过 SSE 转发过来，与 webview 里注入的事件等价
if (location.port === webPort) {
  const events = new EventSource('/wails/events')
  events.onmessage = (message: MessageEvent<string>) => {
    try {
      const event = JSON.parse(message.data) as { name: string; data: unknown }
      window._wails?.dispatchWailsEvent?.(event)
    } catch {
      // 忽略无法解析的载荷
    }
  }
}

createApp(App).mount('#app')
