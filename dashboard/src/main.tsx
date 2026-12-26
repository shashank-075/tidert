import { createRoot } from "react-dom/client";
import App from "./App.tsx";
import "./index.css";
import { applyBrand, loadAppConfig } from "./lib/appConfig";
import { applyTheme, storedTheme } from "./lib/theme";

applyTheme(storedTheme());

loadAppConfig().then((cfg) => {
  applyBrand(cfg);
  createRoot(document.getElementById("root")!).render(<App />);
});
