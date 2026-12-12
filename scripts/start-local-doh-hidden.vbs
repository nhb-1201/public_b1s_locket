' Chay start-local-doh.ps1 khong hien cua so PowerShell (tranh spam cua so khi task kich hoat).
Set sh = CreateObject("WScript.Shell")
sh.Run "powershell -ExecutionPolicy Bypass -WindowStyle Hidden -NoProfile -File ""D:\gcmo-project\public_b1s_locket\scripts\start-local-doh.ps1""", 0, False
