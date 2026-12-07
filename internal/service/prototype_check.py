"""Engine-owned interaction runner. Input is data: HTML and declarative checks."""
import json
import re
import sys

try:
    from playwright.sync_api import expect, sync_playwright
except ImportError:
    print("Install Playwright for the engine's Python and run python -m playwright install chromium.")
    sys.exit(2)

CSP = "<meta http-equiv=\"Content-Security-Policy\" content=\"default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data:; media-src data:; form-action 'none'; base-uri 'none'\">"


def verify(browser, candidate):
    for check in candidate["checks"]:
        with browser.new_context(offline=True, service_workers="block", accept_downloads=False) as context:
            context.route("**/*", lambda route: route.abort())
            page = context.new_page()
            page.set_default_timeout(3000)
            errors = []
            page.on("pageerror", lambda error: errors.append(str(error)[:300]))
            page.set_content('<iframe sandbox="allow-scripts" width="960" height="540"></iframe>')
            page.locator("iframe").evaluate("(frame, html) => frame.srcdoc = html", "<!doctype html>" + CSP + candidate["html"])
            frame = page.frame_locator("iframe")
            for step in check.get("setup", []):
                control = frame.locator(step["target"])
                expect(control).to_be_visible()
                if step.get("key"):
                    control.press(step["key"])
                else:
                    control.click()
            target = frame.locator(check["target"])
            observed = frame.locator(check["observe"])
            expect(target).to_be_visible()
            if observed.count() and observed.is_visible() and check["expected"] in observed.inner_text():
                raise ValueError("Expected text is already visible before the interaction")
            if check.get("key"):
                target.press(check["key"])
            else:
                target.click()
            expect(observed).to_be_visible()
            expect(observed).to_contain_text(check["expected"])
            if errors:
                raise ValueError(errors[0])


def launch_error(error):
    log = str(error)
    match = re.search(r"<launching> (.*?) --", log)
    executable = f" ({match[1]})" if match else ""
    for line in log.splitlines():
        if "Executable doesn't exist" in line:
            return f"{line.strip()}. Run python3 -m playwright install chromium for the engine user."
    for line in log.splitlines():
        if any(marker in line.lower() for marker in (
            "no usable sandbox", "failed to move to new namespace", "operation not permitted",
            "permission denied", "error while loading shared libraries", "fatal:",
        )):
            detail = line.split("[err] ", 1)[-1].strip()
            return f"Sandboxed Chromium failed{executable}. {detail[:400]}"
    return f"Sandboxed Chromium failed{executable}. {log.splitlines()[0] if log else 'Unknown launch error'}"


def main():
    candidate = json.load(sys.stdin)
    with sync_playwright() as playwright:
        try:
            browser = playwright.chromium.launch(chromium_sandbox=True)
            if not candidate["checks"]:
                with browser.new_context(offline=True, service_workers="block") as context:
                    page = context.new_page()
                    page.set_content("<p>Ready</p>")
                    expect(page.get_by_text("Ready")).to_be_visible(timeout=3000)
                browser.close()
                return 0
        except Exception as error:
            print(launch_error(error))
            return 2
        try:
            verify(browser, candidate)
        except Exception as error:
            print(str(error)[:800])
            return 1
        finally:
            browser.close()
    return 0


sys.exit(main())
