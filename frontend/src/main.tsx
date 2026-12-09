import React from 'react'
import {createRoot} from 'react-dom/client'
import './style.css'
import App from './App'

// 主题要在首帧之前定下来，否则会闪一下白底或黑底。
// 优先级：上次手动选的 > 系统偏好 > 深色。
const saved = localStorage.getItem('planlens-theme')
const preferLight = window.matchMedia && window.matchMedia('(prefers-color-scheme: light)').matches
document.documentElement.dataset.theme = saved === 'light' || saved === 'dark' ? saved : preferLight ? 'light' : 'dark'

const container = document.getElementById('root')

const root = createRoot(container!)

root.render(
    <React.StrictMode>
        <App/>
    </React.StrictMode>
)
