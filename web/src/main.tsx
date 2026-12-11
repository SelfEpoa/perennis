import React from 'react'
import ReactDOM from 'react-dom/client'
import { ConfigProvider, theme } from 'antd'
import zhCN from 'antd/locale/zh_CN'
import App from './App'
import './styles.css'

ReactDOM.createRoot(document.getElementById('root')!).render(
  <React.StrictMode>
    <ConfigProvider
      locale={zhCN}
      theme={{
        algorithm: theme.darkAlgorithm,
        token: {
          colorPrimary: '#4da3ff',
          colorBgBase: '#070a10',
          colorBgContainer: '#111823',
          colorBorder: '#1e2836',
          colorText: '#dfe7f2',
          colorTextSecondary: '#8fa0b8',
          borderRadius: 9,
          fontFamily:
            "'Inter', -apple-system, BlinkMacSystemFont, 'Segoe UI', 'PingFang SC', 'Microsoft YaHei', sans-serif",
          fontSize: 13.5,
        },
      }}
    >
      <App />
    </ConfigProvider>
  </React.StrictMode>,
)
