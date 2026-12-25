import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { createApp } from "./router";
import "./styles.css";

const root = document.getElementById("root");
if (!root) throw new Error("index.html has no #root");
createRoot(root).render(<StrictMode>{createApp().element}</StrictMode>);
