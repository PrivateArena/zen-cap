cd /media/username/home/Deve/zen-cap/cmd/autobox && ./box.sh build 2>&1 | tail -3 && ./box.sh up 2>&1 | tail -8
Or
cd /media/username/home/Deve/zen-cap/cmd/autobox && timeout 45 ./box.sh up 2>&1 | tail -3; echo "pipeline exit=$?"; ./box.sh down 2>&1 | tail -3; pgrep -af 'Xvfb :99|out/autobox' || echo "nothing of ours left"

Will hang, need to ensure that it won't hang regardless as it's time consuming to terminate agent mistakes causing it to hang

The autobox environment should works like async, no hard blocking the cause the command of agent to be locked in